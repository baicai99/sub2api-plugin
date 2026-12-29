package scoring

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"sub2api-plugin-host/internal/telemetry"
)

// -----------------------------------------------------------------------------
// AC1: Plugin Enabled Dual Gate (Fail-Closed Scheduler + Service 5-Point Guard) & Diagnostics
// -----------------------------------------------------------------------------

func TestScheduler_PluginDisabledZeroWritesZeroQueriesAndDiagnostics(t *testing.T) {
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.Scheduling.Mode = "auto"
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatal(err)
	}

	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	repo := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 1, Name: "acc-1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50},
		},
	}
	syncClient := &mockAlertSyncClient{}
	syncClient.hasDefault.Store(true)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewService(repo, store, cfgStore, syncClient, logger)
	obs := &captureTickObserver{}
	svc.SetTickObserver(obs)

	// 1. Fail-Closed Scheduler: without SetPluginEnabled, 3 ticks execute 0 queries, 0 writes, 0 alerts.
	sched := NewScheduler(svc, cfgStore, logger)
	sched.SetHealthInspectEnabled(func() bool { return true })
	var warned bool
	for i := 0; i < 3; i++ {
		sched.runTickIfGated(context.Background(), &warned)
	}
	if repo.activeQueryCalls != 0 || syncClient.execCalls.Load() != 0 || len(obs.list()) != 0 {
		t.Fatalf("unset pluginEnabled must fail closed: queries=%d writes=%d alerts=%d",
			repo.activeQueryCalls, syncClient.execCalls.Load(), len(obs.list()))
	}
	diag := sched.Diagnostics()
	if diag.PluginEnabled || diag.AutoApplyReady {
		t.Fatalf("expected PluginEnabled=false AutoApplyReady=false, got %+v", diag)
	}

	// 2. Toggle enabled=true -> 1 tick runs, diagnostics record success; then toggle enabled=false -> >=3 ticks = 0 activity.
	var enabled atomic.Bool
	enabled.Store(true)
	svc.SetPluginEnabled(enabled.Load)
	sched.SetPluginEnabled(enabled.Load)

	sched.runTickIfGated(context.Background(), &warned)
	diag = sched.Diagnostics()
	if !diag.PluginEnabled || diag.Mode != "auto" || !diag.AutoApplyReady || diag.ConsecutiveFailures != 0 || diag.LastSuccessAt == nil {
		t.Fatalf("unexpected diagnostics after enabled tick: %+v", diag)
	}
	qAfterEnabled := repo.activeQueryCalls
	wAfterEnabled := syncClient.execCalls.Load()
	aAfterEnabled := len(obs.list())

	// Disable plugin
	enabled.Store(false)
	for i := 0; i < 4; i++ {
		sched.runTickIfGated(context.Background(), &warned)
	}
	// Also directly invoke Gate 2 service methods while disabled -> 0 queries / 0 writes / 0 alerts.
	if svc.AutoApplyReady() {
		t.Fatalf("AutoApplyReady must be false when plugin disabled")
	}
	dryFalse := false
	if rec, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &dryFalse}, ForwardedAuth{AuthType: "scheduler"}, "auto"); rec != nil || !errors.Is(err, errPluginDisabled) {
		t.Fatalf("ApplyScheduling auto while disabled must return (nil, errPluginDisabled), got (%+v, %v)", rec, err)
	}
	if err := svc.RunScheduledTick(context.Background()); !errors.Is(err, errPluginDisabled) {
		t.Fatalf("RunScheduledTick while disabled expected errPluginDisabled, got %v", err)
	}
	if err := svc.RunHealthInspectTick(context.Background()); !errors.Is(err, errPluginDisabled) {
		t.Fatalf("RunHealthInspectTick while disabled expected errPluginDisabled, got %v", err)
	}
	if repo.activeQueryCalls != qAfterEnabled || syncClient.execCalls.Load() != wAfterEnabled || len(obs.list()) != aAfterEnabled {
		t.Fatalf("disabled plugin must produce 0 queries/writes/alerts: q=%d->%d w=%d->%d a=%d->%d",
			qAfterEnabled, repo.activeQueryCalls, wAfterEnabled, syncClient.execCalls.Load(), aAfterEnabled, len(obs.list()))
	}

	// 3. Re-enable and verify diagnostics on missing key (admin_credential_required) and 401 failure.
	enabled.Store(true)
	syncClient.hasDefault.Store(false)
	sched.runTickIfGated(context.Background(), &warned)
	diag = sched.Diagnostics()
	if diag.ConsecutiveFailures != 1 || diag.LastErrorCode != "admin_credential_required" {
		t.Fatalf("expected admin_credential_required diagnostics, got %+v", diag)
	}

	syncClient.hasDefault.Store(true)
	syncClient.failErr = &UpstreamAuthError{StatusCode: 401}
	sched.runTickIfGated(context.Background(), &warned)
	diag = sched.Diagnostics()
	if diag.ConsecutiveFailures != 2 || diag.LastErrorCode != "upstream_auth_failed_401" {
		t.Fatalf("expected upstream_auth_failed_401 diagnostics, got %+v", diag)
	}
}

// -----------------------------------------------------------------------------
// AC4: Persistence Health, Pre-Write Fail-Closed, Safe Guard, No-Clobber, f.Sync, purgeGen
// -----------------------------------------------------------------------------

func TestStore_CheckWritable_StrayProbeCleanupAndErrorClassification(t *testing.T) {
	dir := t.TempDir()
	scoringDir := filepath.Join(dir, "scoring")
	if err := os.MkdirAll(scoringDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(scoringDir, ".write-probe-leftover")
	if err := os.WriteFile(stray, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stray); !os.IsNotExist(err) {
		t.Fatalf("NewStore must clean stray .write-probe-* files, stat err=%v", err)
	}
	if err := st.CheckWritable(); err != nil {
		t.Fatalf("CheckWritable on healthy dir failed: %v", err)
	}

	// State path replaced with directory -> CheckWritable detects EISDIR.
	if err := os.MkdirAll(st.StatePath(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := st.CheckWritable(); err == nil {
		t.Fatalf("expected CheckWritable to fail when state.json is a directory")
	} else if code := classifyPersistenceErrorCode(err); code != "io_error" {
		t.Fatalf("expected io_error for EISDIR, got %q (err=%v)", code, err)
	}
	_ = os.Remove(st.StatePath())

	// Fault injection hook error classification (deterministic under UID 0 too).
	cases := []struct {
		err  error
		want string
	}{
		{syscall.ENOSPC, "disk_full"},
		{syscall.EROFS, "read_only_fs"},
		{syscall.EACCES, "permission_denied"},
		{syscall.EMFILE, "too_many_open_files"},
		{syscall.EDQUOT, "quota_exceeded"},
		{syscall.EIO, "io_error"},
		{errCorruptScoringState, "corrupt_state"},
	}
	for _, tc := range cases {
		st.testCheckWritableHook = func() error { return tc.err }
		gotErr := st.CheckWritable()
		if gotErr == nil {
			t.Fatalf("expected injected error %v", tc.err)
		}
		if got := classifyPersistenceErrorCode(gotErr); got != tc.want {
			t.Fatalf("classify(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
	st.testCheckWritableHook = nil
}

func TestStore_LoadStateDetailed_All6CombinationsAndNoEmptyClobber(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Both missing -> fresh_empty, Degraded=false
	res := st.LoadStateDetailed()
	if res.Outcome != StateLoadFreshEmpty || res.Degraded || res.RecoveredFromBackup {
		t.Fatalf("combo 1 (both missing) got %+v", res)
	}

	// 2. Main missing + backup corrupt -> Degraded=true (R5 fix!)
	if err := os.WriteFile(st.StateBackupPath(), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = st.LoadStateDetailed()
	if res.Outcome != StateLoadDegraded || !res.Degraded {
		t.Fatalf("combo 2 (main missing + bak corrupt) must be Degraded, got %+v", res)
	}

	// 2b. Main missing + backup "null" -> Degraded=true
	if err := os.WriteFile(st.StateBackupPath(), []byte("null\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = st.LoadStateDetailed()
	if res.Outcome != StateLoadDegraded || !res.Degraded {
		t.Fatalf("combo 2b (main missing + bak null) must be Degraded, got %+v", res)
	}

	// 3. Main valid -> ok, Degraded=false
	validState := ScoringStateFile{
		SchemaVersion: 1,
		Accounts: map[string]AccountScoringState{
			"10": {AccountID: 10, CircuitBrokenByPlugin: true},
		},
	}
	if err := st.SaveState(validState); err != nil {
		t.Fatal(err)
	}
	// Save a second time so .bak is also valid.
	if err := st.SaveState(validState); err != nil {
		t.Fatal(err)
	}
	res = st.LoadStateDetailed()
	if res.Outcome != StateLoadOK || res.Degraded || !res.State.Accounts["10"].CircuitBrokenByPlugin {
		t.Fatalf("combo 3 (main valid) got %+v", res)
	}

	// 4. Main missing + backup valid -> recovered_from_backup, Degraded=false
	if err := os.Remove(st.StatePath()); err != nil {
		t.Fatal(err)
	}
	res = st.LoadStateDetailed()
	if res.Outcome != StateLoadRecoveredFromBackup || res.Degraded || !res.RecoveredFromBackup || !res.State.Accounts["10"].CircuitBrokenByPlugin {
		t.Fatalf("combo 4 (main missing + bak valid) got %+v", res)
	}

	// 5. Main corrupt + backup valid -> recovered_from_backup, Degraded=false
	if err := os.WriteFile(st.StatePath(), []byte("   "), 0o644); err != nil {
		t.Fatal(err)
	}
	res = st.LoadStateDetailed()
	if res.Outcome != StateLoadRecoveredFromBackup || res.Degraded || !res.RecoveredFromBackup {
		t.Fatalf("combo 5 (main empty + bak valid) got %+v", res)
	}

	// 6. Both corrupt -> Degraded=true, and RunScheduledTick (dry_run persistState=true) MUST NOT clobber disk!
	corruptMain := []byte("{broken-main-bytes-keep-intact")
	corruptBak := []byte("{broken-bak-bytes-keep-intact")
	if err := os.WriteFile(st.StatePath(), corruptMain, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.StateBackupPath(), corruptBak, 0o644); err != nil {
		t.Fatal(err)
	}
	mainSumBefore := sha256.Sum256(corruptMain)
	bakSumBefore := sha256.Sum256(corruptBak)

	cfgStore, err := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.Scheduling.Mode = "dry_run"
	_ = cfgStore.Save(cfg)

	repo := &mockFeatureRepo{
		opsEnabled: true,
		accounts:   []telemetry.AccountRuntimeRow{{ID: 10, Name: "a10", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50}},
	}
	svc := NewService(repo, st, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := svc.RunScheduledTick(context.Background()); err != nil {
		t.Fatalf("dry_run RunScheduledTick failed: %v", err)
	}
	gotMain, _ := os.ReadFile(st.StatePath())
	gotBak, _ := os.ReadFile(st.StateBackupPath())
	if sha256.Sum256(gotMain) != mainSumBefore || sha256.Sum256(gotBak) != bakSumBefore {
		t.Fatalf("degraded state load MUST NOT clobber state.json or state.json.bak!")
	}
	ph := svc.PersistenceHealth()
	if !ph.StateLoadDegraded || !ph.SafeGuardActive {
		t.Fatalf("expected PersistenceHealth StateLoadDegraded=true SafeGuardActive=true, got %+v", ph)
	}
}

func TestService_LiveApplyAndRollback_PreWriteFailClosedAndHTTP503(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.Scheduling.Mode = "auto"
	_ = cfgStore.Save(cfg)

	// Seed an audit run for rollback test before injecting write failure.
	if err := store.AppendAudit(PriorityAuditRecord{
		RunID:   "apply-seed-01",
		Trigger: "manual",
		DryRun:  false,
		Changes: []PriorityApplyChange{
			{AccountID: 1, AccountName: "a1", OldPriority: 50, NewPriority: 10, PriorityDelta: -40, Status: "applied"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	repo := &mockFeatureRepo{
		opsEnabled: true,
		accounts:   []telemetry.AccountRuntimeRow{{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50}},
	}
	syncClient := &mockAlertSyncClient{}
	syncClient.hasDefault.Store(true)

	svc := NewService(repo, store, cfgStore, syncClient, slog.New(slog.NewTextHandler(io.Discard, nil)))
	obs := &captureTickObserver{}
	svc.SetTickObserver(obs)
	h := NewHandler(svc, &stubEnabledChecker{enabled: true})
	mux := http.NewServeMux()
	h.RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	// 1. Disk full on precheck -> 0 Sub2API writes, HTTP 503 PERSISTENCE_UNAVAILABLE, auto tick emits persistence_precheck_failed.
	store.testCheckWritableHook = func() error { return syscall.ENOSPC }

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/apply", bytes.NewBufferString(`{"dry_run":false}`)))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "PERSISTENCE_UNAVAILABLE") {
		t.Fatalf("expected 503 PERSISTENCE_UNAVAILABLE on live apply, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/rollback", bytes.NewBufferString(`{"run_id":"apply-seed-01","dry_run":false}`)))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "PERSISTENCE_UNAVAILABLE") {
		t.Fatalf("expected 503 PERSISTENCE_UNAVAILABLE on live rollback, got %d: %s", rec.Code, rec.Body.String())
	}
	dryFalse := false
	if _, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &dryFalse}, ForwardedAuth{AuthType: "scheduler"}, "auto"); !errors.Is(err, ErrPersistenceUnavailable) {
		t.Fatalf("expected ErrPersistenceUnavailable on auto apply, got %v", err)
	}
	if syncClient.execCalls.Load() != 0 {
		t.Fatalf("pre-write fail-closed must perform 0 Sub2API writes, got %d", syncClient.execCalls.Load())
	}
	snaps := obs.list()
	if len(snaps) != 1 || snaps[0].AutoApplyError != "persistence_precheck_failed" || len(snaps[0].Accounts) != 1 {
		t.Fatalf("expected auto tick snapshot with persistence_precheck_failed and fresh accounts, got %+v", snaps)
	}
	ph := svc.PersistenceHealth()
	if ph.StateHealthy || ph.AuditHealthy || !ph.SafeGuardActive || ph.LastErrorCode != "disk_full" {
		t.Fatalf("unexpected persistence health after precheck ENOSPC: %+v", ph)
	}

	// 2. State load degraded -> 0 Sub2API writes, HTTP 503 STATE_LOAD_DEGRADED.
	store.testCheckWritableHook = nil
	store.testLoadStateHook = func() (StateLoadResult, bool) {
		return StateLoadResult{
			State:      emptyScoringState(),
			Outcome:    StateLoadDegraded,
			Degraded:   true,
			PrimaryErr: syscall.EMFILE,
		}, true
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/apply", bytes.NewBufferString(`{"dry_run":false}`)))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "STATE_LOAD_DEGRADED") {
		t.Fatalf("expected 503 STATE_LOAD_DEGRADED on live apply, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/rollback", bytes.NewBufferString(`{"run_id":"apply-seed-01","dry_run":false}`)))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "STATE_LOAD_DEGRADED") {
		t.Fatalf("expected 503 STATE_LOAD_DEGRADED on live rollback, got %d: %s", rec.Code, rec.Body.String())
	}
	if syncClient.execCalls.Load() != 0 {
		t.Fatalf("degraded state load must perform 0 Sub2API writes, got %d", syncClient.execCalls.Load())
	}
}

func TestService_PostWriteSaveStateFailure_SafeGuardBlocksCircuitBreakAndSelfHeals(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.AlgorithmVersion = telemetry.AlgorithmVersionV2
	cfg.Scoring.Scheduling.Mode = "auto"
	v2 := cfg.Scoring.EffectiveV2()
	v2.TTFTCircuitBreakConfirmTicks = 1
	v2.TTFTCircuitBreakAvgMs = 10000
	v2.TTFTCircuitBreakMinSamples = 2
	v2.TTFTCircuitBreakDisableSchedulable = telemetry.BoolPtr(true)
	v2.TTFTCircuitBreakMaxGroupDisablePct = 50
	cfg.Scoring.V2 = &v2
	_ = cfgStore.Save(cfg)

	slowTTFT := 25000
	fastTTFT := 400
	repo := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 1, Name: "stalled-1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50},
			{ID: 2, Name: "healthy-2", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1},
		},
		usageMulti: map[int64]MultiWindowUsageRow{
			1: {
				AccountID:            1,
				Short:                WindowUsageStats{SuccessCount: 5, TTFTSampleCount: 5, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowTTFT, TTFTSlowCount: 5, TTFTSlowSpanSec: 600},
				Medium:               WindowUsageStats{SuccessCount: 5, TTFTSampleCount: 5, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowTTFT},
				Long:                 WindowUsageStats{SuccessCount: 5, TTFTSampleCount: 5, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowTTFT},
				BurstSuccessCount:    5,
				BurstTTFTSampleCount: 5,
				BurstTTFTAvgMs:       &slowTTFT,
				BurstTTFTSlowCount:   5,
			},
			2: {
				AccountID:         2,
				Short:             WindowUsageStats{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: &fastTTFT, TTFTP50Ms: &fastTTFT, TTFTP95Ms: &fastTTFT},
				Medium:            WindowUsageStats{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: &fastTTFT, TTFTP50Ms: &fastTTFT, TTFTP95Ms: &fastTTFT},
				Long:              WindowUsageStats{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: &fastTTFT, TTFTP50Ms: &fastTTFT, TTFTP95Ms: &fastTTFT},
				BurstSuccessCount: 20,
			},
		},
	}

	var (
		mu             sync.Mutex
		seenPlans      [][]PriorityChangePlan
	)
	syncClient := &recordingPlanSyncClient{
		onPlan: func(plan []PriorityChangePlan) {
			mu.Lock()
			seenPlans = append(seenPlans, append([]PriorityChangePlan(nil), plan...))
			mu.Unlock()
		},
	}

	svc := NewService(repo, store, cfgStore, syncClient, slog.New(slog.NewTextHandler(io.Discard, nil)))
	obs := &captureTickObserver{}
	svc.SetTickObserver(obs)

	// Tick 1: SaveState fails post-write with ENOSPC -> SafeGuard activates, PendingStateDirty=true,
	// RunScheduledTick returns errAutoApplyPersistenceSaveFailed, snapshot reports persistence_save_failed.
	store.testSaveStateHook = func() error { return syscall.ENOSPC }
	err = svc.RunScheduledTick(context.Background())
	if !errors.Is(err, errAutoApplyPersistenceSaveFailed) {
		t.Fatalf("expected errAutoApplyPersistenceSaveFailed on tick 1, got %v", err)
	}
	ph := svc.PersistenceHealth()
	if ph.StateHealthy || !ph.SafeGuardActive || !ph.PendingStateDirty || ph.SafeGuardReason != "state_save_failed" || ph.LastErrorCode != "disk_full" {
		t.Fatalf("unexpected persistence health after post-write save failure: %+v", ph)
	}
	snaps := obs.list()
	if len(snaps) != 1 || snaps[0].AutoApplyError != "persistence_save_failed" {
		t.Fatalf("expected persistence_save_failed snapshot on tick 1, got %+v", snaps)
	}

	// Tick 2: Disk recovers -> SafeGuard blocks NEW schedulable=false during probe tick,
	// persists both state + audit, and self-heals SafeGuardActive=false!
	// Note: reset account 1 in repo as still schedulable=true (simulating another account needing CB)
	// and verify tick 2 strips TargetSchedulable=false and records safe_guard_blocked_circuit_break:1.
	store.testSaveStateHook = nil
	if err := svc.RunScheduledTick(context.Background()); err != nil {
		t.Fatalf("tick 2 probe recovery failed: %v", err)
	}
	mu.Lock()
	if len(seenPlans) < 2 {
		mu.Unlock()
		t.Fatalf("expected at least 2 recorded plans")
	}
	tick1Plan := seenPlans[0]
	tick2Plan := seenPlans[1]
	mu.Unlock()
	hadTick1CB := false
	for _, p := range tick1Plan {
		if p.TargetSchedulable != nil && !*p.TargetSchedulable {
			hadTick1CB = true
		}
	}
	if !hadTick1CB {
		t.Fatalf("tick 1 test fixture must trigger a real TargetSchedulable=false circuit break, got %+v", tick1Plan)
	}
	for _, p := range tick2Plan {
		if p.TargetSchedulable != nil && !*p.TargetSchedulable {
			t.Fatalf("safe-guard must block new schedulable=false during recovery probe tick, got plan=%+v", p)
		}
	}
	ph = svc.PersistenceHealth()
	if !ph.StateHealthy || !ph.AuditHealthy || ph.SafeGuardActive || ph.PendingStateDirty {
		t.Fatalf("expected persistence health self-healed after tick 2, got %+v", ph)
	}
	// Verify latest audit record contains safe_guard_blocked_circuit_break:1
	audits, aErr := store.ListAudit(5)
	if aErr != nil || len(audits) == 0 {
		t.Fatalf("ListAudit failed: %v", aErr)
	}
	foundSGWarn := false
	for _, w := range audits[0].PersistenceWarnings {
		if strings.HasPrefix(w, "safe_guard_blocked_circuit_break:") {
			foundSGWarn = true
		}
	}
	if !foundSGWarn {
		t.Fatalf("expected safe_guard_blocked_circuit_break warning in tick 2 audit record, got %+v", audits[0].PersistenceWarnings)
	}
}

type recordingPlanSyncClient struct {
	onPlan func([]PriorityChangePlan)
}

func (r *recordingPlanSyncClient) HasDefaultAPIKey() bool { return true }
func (r *recordingPlanSyncClient) ExecutePriorityPlan(_ context.Context, plan []PriorityChangePlan, _ ForwardedAuth, dryRun bool) ([]PriorityApplyChange, error) {
	if r.onPlan != nil {
		r.onPlan(plan)
	}
	out := make([]PriorityApplyChange, len(plan))
	for i, p := range plan {
		ch := newBaseApplyChange(p)
		if p.SkipReason != "" {
			ch.Status = "skipped"
			ch.Reason = p.SkipReason
		} else if dryRun {
			ch.Status = "dry_run"
		} else {
			ch.Status = "applied"
			if p.NewPriority != p.OldPriority {
				ch.PriorityApplied = boolPtr(true)
			}
			if p.TargetSchedulable != nil {
				ch.SchedulableApplied = boolPtr(true)
			}
		}
		out[i] = ch
	}
	return out, nil
}

func TestRace_PurgeAll_ZeroResurrectionAndNoDailyDirRecreated(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	repo := &mockFeatureRepo{
		opsEnabled: true,
		accounts:   []telemetry.AccountRuntimeRow{{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50}},
	}
	svc := NewService(repo, store, cfgStore, &recordingPlanSyncClient{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	// Capture stale generation before purge.
	staleGen := store.PurgeGen()

	// Concurrent writers racing with PurgeAll.
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			_ = store.SaveStateIfGen(staleGen, ScoringStateFile{SchemaVersion: 1, Accounts: map[string]AccountScoringState{}})
			_ = store.AppendAuditIfGen(staleGen, PriorityAuditRecord{RunID: fmt.Sprintf("stale-%d", id), DryRun: true})
			_ = store.SaveDailyReportIfGen(staleGen, &DailyReport{Date: "2026-12-28", Timezone: "UTC"}, 90)
			_ = store.SaveAdminAPIKeyIfGen(staleGen, "stale-key")
			_, _ = store.AddLatencySamplesIfGen(staleGen, []ManualLatencySample{{AccountID: 1, LatencyMs: 100, Status: "success"}}, time.Now().UTC())
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		if pErr := svc.PurgeAll(); pErr != nil {
			t.Errorf("PurgeAll failed: %v", pErr)
		}
	}()
	close(start)
	wg.Wait()

	// After PurgeAll, any writer holding staleGen MUST be fenced with ErrStorePurged and create 0 files.
	if err := store.SaveStateIfGen(staleGen, ScoringStateFile{SchemaVersion: 1}); !errors.Is(err, ErrStorePurged) {
		t.Fatalf("expected ErrStorePurged from SaveStateIfGen, got %v", err)
	}
	if err := store.AppendAuditIfGen(staleGen, PriorityAuditRecord{RunID: "late"}); !errors.Is(err, ErrStorePurged) {
		t.Fatalf("expected ErrStorePurged from AppendAuditIfGen, got %v", err)
	}
	if err := store.SaveDailyReportIfGen(staleGen, &DailyReport{Date: "2026-12-28"}, 90); !errors.Is(err, ErrStorePurged) {
		t.Fatalf("expected ErrStorePurged from SaveDailyReportIfGen, got %v", err)
	}
	if err := store.SaveAdminAPIKeyIfGen(staleGen, "late-key"); !errors.Is(err, ErrStorePurged) {
		t.Fatalf("expected ErrStorePurged from SaveAdminAPIKeyIfGen, got %v", err)
	}
	if _, err := store.AddLatencySamplesIfGen(staleGen, []ManualLatencySample{{AccountID: 1, LatencyMs: 50, Status: "success"}}, time.Now().UTC()); !errors.Is(err, ErrStorePurged) {
		t.Fatalf("expected ErrStorePurged from AddLatencySamplesIfGen, got %v", err)
	}
	if err := store.CheckWritableIfGen(staleGen); !errors.Is(err, ErrStorePurged) {
		t.Fatalf("expected ErrStorePurged from CheckWritableIfGen, got %v", err)
	}

	// Verify scoring directory & scoring/daily are NOT left behind after PurgeAll.
	if err := svc.PurgeAll(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "scoring")); !os.IsNotExist(err) {
		t.Fatalf("scoring dir must not exist after PurgeAll, stat err=%v", err)
	}
	if _, err := os.Stat(store.LatencySamplesPath()); !os.IsNotExist(err) {
		t.Fatalf("latency-samples.json must not exist after PurgeAll, stat err=%v", err)
	}
}

// -----------------------------------------------------------------------------
// AC5: Rollback Guardrail Decoupling (500 Pin Cap) & Two-Step Write Compensation / partial_failed
// -----------------------------------------------------------------------------

func TestService_Rollback_GuardrailDecoupling_500PinCapStillPausesAutoMode(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}

	// Fill PinnedAccountIDs to exact 500 cap (IDs 1001..1500) and set Mode = "auto".
	pinned := make([]int64, telemetry.MaxPinnedAccountIDs)
	for i := range pinned {
		pinned[i] = int64(1001 + i)
	}
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.Scheduling.Mode = "auto"
	cfg.Scoring.Scheduling.PinnedAccountIDs = pinned
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("seed 500 pins: %v", err)
	}

	if err := store.AppendAudit(PriorityAuditRecord{
		RunID:   "apply-cap-test",
		Trigger: "auto",
		DryRun:  false,
		Changes: []PriorityApplyChange{
			{AccountID: 20, AccountName: "a20", OldPriority: 50, NewPriority: 10, PriorityDelta: -40, Status: "applied"},
			{AccountID: 10, AccountName: "a10", OldPriority: 50, NewPriority: 15, PriorityDelta: -35, Status: "applied"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(&mockFeatureRepo{opsEnabled: true}, store, cfgStore, &recordingPlanSyncClient{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	dryFalse := false
	pauseTrue := true
	resp, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
		RunID:         "apply-cap-test",
		DryRun:        &dryFalse,
		PauseAutoMode: &pauseTrue,
		PinRolledBack: true,
	}, ForwardedAuth{AuthType: "api_key"})
	if err != nil {
		t.Fatalf("RollbackScheduling failed: %v", err)
	}
	if !resp.PausedAutoMode || resp.SchedulingModeAfter != "dry_run" {
		t.Fatalf("pause_auto_mode MUST succeed even when 500 pins full! got PausedAutoMode=%v ModeAfter=%q", resp.PausedAutoMode, resp.SchedulingModeAfter)
	}
	if gotMode := cfgStore.Get().EffectiveScoring().Scheduling.Mode; gotMode != "dry_run" {
		t.Fatalf("persisted mode must be dry_run, got %q", gotMode)
	}
	if len(resp.NewlyPinnedAccountIDs) != 0 || len(resp.SkippedPinAccountIDs) != 2 || resp.SkippedPinAccountIDs[0] != 10 || resp.SkippedPinAccountIDs[1] != 20 {
		t.Fatalf("expected deterministic SkippedPinAccountIDs=[10 20], got newly=%v skipped=%v", resp.NewlyPinnedAccountIDs, resp.SkippedPinAccountIDs)
	}
	if len(resp.GuardrailWarnings) == 0 || !strings.Contains(resp.GuardrailWarnings[0], "pin_limit_reached") {
		t.Fatalf("expected pin_limit_reached guardrail warning, got %v", resp.GuardrailWarnings)
	}
}

func TestSyncClient_TwoStepWrite_CompensationAndPartialFailedRollback(t *testing.T) {
	type call struct {
		Method string
		Path   string
		Body   string
	}
	var (
		mu           sync.Mutex
		calls        []call
		failSched    atomic.Bool
		failCompPUT  atomic.Bool
		putCount     atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, call{Method: r.Method, Path: r.URL.Path, Body: strings.TrimSpace(string(b))})
		mu.Unlock()
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/schedulable") && failSched.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodPut {
			n := putCount.Add(1)
			if n >= 2 && failCompPUT.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewSub2APIAdminClient(srv.URL, "admin-key")
	f := false

	// Case A: Step 1 PUT succeeds, Step 2 POST fails 503, Compensation PUT succeeds -> status="failed", PriorityApplied=false, reason contains priority_compensated.
	failSched.Store(true)
	failCompPUT.Store(false)
	putCount.Store(0)
	changesA, err := client.ExecutePriorityPlan(context.Background(), []PriorityChangePlan{
		{AccountID: 77, AccountName: "acc-77", OldPriority: 10, NewPriority: 600, PriorityDelta: 590, OldSchedulable: true, TargetSchedulable: &f, Action: PriorityActionCircuitBreak},
	}, ForwardedAuth{}, false)
	if err != nil {
		t.Fatalf("Case A unexpected batch error: %v", err)
	}
	chA := changesA[0]
	if chA.Status != "failed" || chA.PriorityApplied == nil || *chA.PriorityApplied || chA.SchedulableApplied == nil || *chA.SchedulableApplied {
		t.Fatalf("Case A expected compensated failed change, got %+v", chA)
	}
	if !strings.Contains(chA.Reason, "priority_compensated") {
		t.Fatalf("Case A reason missing priority_compensated: %q", chA.Reason)
	}
	mu.Lock()
	if len(calls) != 3 || calls[0].Method != "PUT" || calls[1].Method != "POST" || calls[2].Method != "PUT" || !strings.Contains(calls[2].Body, `"priority":10`) {
		t.Fatalf("Case A expected PUT(600)->POST(false)->PUT(10), got %+v", calls)
	}
	calls = nil
	mu.Unlock()

	// Case B: Step 1 PUT succeeds, Step 2 POST fails 503, Compensation PUT fails 500 -> status="partial_failed", PriorityApplied=true, SchedulableApplied=false!
	failSched.Store(true)
	failCompPUT.Store(true)
	putCount.Store(0)
	changesB, err := client.ExecutePriorityPlan(context.Background(), []PriorityChangePlan{
		{AccountID: 88, AccountName: "acc-88", OldPriority: 10, NewPriority: 600, PriorityDelta: 590, OldSchedulable: true, TargetSchedulable: &f, Action: PriorityActionCircuitBreak},
	}, ForwardedAuth{}, false)
	if err != nil {
		t.Fatalf("Case B unexpected batch error: %v", err)
	}
	chB := changesB[0]
	if chB.Status != "partial_failed" || chB.PriorityApplied == nil || !*chB.PriorityApplied || chB.SchedulableApplied == nil || *chB.SchedulableApplied {
		t.Fatalf("Case B expected partial_failed with PriorityApplied=true SchedulableApplied=false, got %+v", chB)
	}
	if !strings.Contains(chB.Reason, "compensation_failed_http_500") {
		t.Fatalf("Case B reason missing compensation_failed_http_500: %q", chB.Reason)
	}

	// Verify summarizeApplyChanges counts partial_failed in BOTH Failed and PartialFailed.
	sum := summarizeApplyChanges([]PriorityChangePlan{{AccountID: 88}}, changesB)
	if sum.Failed != 1 || sum.PartialFailed != 1 {
		t.Fatalf("expected Failed=1 PartialFailed=1, got %+v", sum)
	}

	// Verify RollbackScheduling of partial_failed sends ONLY PUT priority=10 and ZERO POST schedulable!
	dir := t.TempDir()
	store, _ := NewStore(dir)
	cfgStore, _ := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	if err := store.AppendAudit(PriorityAuditRecord{
		RunID:   "apply-partial-88",
		Trigger: "auto",
		DryRun:  false,
		Summary: sum,
		Changes: changesB,
	}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	calls = nil
	mu.Unlock()
	failSched.Store(false)
	failCompPUT.Store(false)
	putCount.Store(0)

	svc := NewService(&mockFeatureRepo{opsEnabled: true}, store, cfgStore, client, slog.New(slog.NewTextHandler(io.Discard, nil)))
	dryFalse := false
	rbResp, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
		RunID:  "apply-partial-88",
		DryRun: &dryFalse,
	}, ForwardedAuth{AuthType: "api_key"})
	if err != nil {
		t.Fatalf("Rollback of partial_failed failed: %v", err)
	}
	if rbResp.Summary.Applied != 1 {
		t.Fatalf("expected 1 applied rollback for partial_failed, got %+v", rbResp.Summary)
	}
	mu.Lock()
	if len(calls) != 1 || calls[0].Method != http.MethodPut || !strings.Contains(calls[0].Body, `"priority":10`) {
		t.Fatalf("rollback of partial_failed MUST issue strictly 1 PUT priority=10 and 0 POST schedulable, got %+v", calls)
	}
	mu.Unlock()

	// Verify audit rollback link metadata marks partial_failed target run as RollbackStatus="full".
	auditRec, found, err := store.GetAuditByRunID("apply-partial-88")
	if err != nil || !found || auditRec.RollbackStatus != "full" {
		t.Fatalf("expected RollbackStatus=full for rolled-back partial_failed run, got found=%v rec=%+v err=%v", found, auditRec, err)
	}
}

// -----------------------------------------------------------------------------
// AC7: VerifyAdminAPIKey Hardening (No Redirect, Strict JSON, Reject 423)
// -----------------------------------------------------------------------------

func TestVerifyAdminAPIKey_RejectsRedirectHTMLMalformedAnd423(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("x-api-key") {
		case "redirect-key":
			http.Redirect(w, r, "/login-ok", http.StatusFound)
		case "html-key":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html><body>Login</body></html>"))
		case "empty-json-key":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case "nonzero-code-key":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":401,"data":{"items":[]}}`))
		case "trailing-json-key":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":0,"data":{"items":[]}} garbage`))
		case "locked-json-key":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusLocked)
			_, _ = w.Write([]byte(`{"code":423,"reason":"compliance_ack"}`))
		case "locked-html-key":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusLocked)
			_, _ = w.Write([]byte(`<html>locked</html>`))
		case "good-key":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":0,"data":{"items":[]}}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer srv.Close()

	client := NewSub2APIAdminClient(srv.URL, "")
	ctx := context.Background()

	for _, bad := range []string{"redirect-key", "html-key", "empty-json-key", "nonzero-code-key", "trailing-json-key", "locked-html-key"} {
		err := client.VerifyAdminAPIKey(ctx, bad)
		if !errors.Is(err, ErrUpstreamUnreachable) {
			t.Fatalf("key %q expected ErrUpstreamUnreachable, got %v", bad, err)
		}
	}
	if err := client.VerifyAdminAPIKey(ctx, "locked-json-key"); !errors.Is(err, ErrUpstreamComplianceLocked) || !errors.Is(err, ErrUpstreamAuthFailed) {
		t.Fatalf("locked-json-key expected ErrUpstreamComplianceLocked, got %v", err)
	}
	if err := client.VerifyAdminAPIKey(ctx, "good-key"); err != nil {
		t.Fatalf("good-key expected nil, got %v", err)
	}
}

// -----------------------------------------------------------------------------
// AC8: QueryAccountsForWindow 0-Deleted Fast Path, DST 25h Error Clamp, ExactQuantilesDegraded
// -----------------------------------------------------------------------------

func TestQueryAccountsForWindow_ZeroDeletedSkipsOpsScanAndStep2CFailsOpen(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(60 * 24 * time.Hour)

	// 1. Zero soft-deleted accounts -> strictly 1 query (accounts table only), 0 usage_logs / ops_error_logs!
	qZeroDel := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if strings.Contains(sql, "ops_error_logs") || strings.Contains(sql, "usage_logs") {
				t.Fatalf("zero soft-deleted accounts MUST NOT query usage_logs or ops_error_logs:\n%s", sql)
			}
			return &fakePGRows{
				data: [][]any{
					{int64(1), "a1", "anthropic", "oauth", "active", 1, true, (*string)(nil), (*time.Time)(nil), (*time.Time)(nil), (*time.Time)(nil), (*string)(nil), (*time.Time)(nil), false},
				},
			}, nil
		},
	}
	repo0 := &PostgresFeatureRepo{queryer: qZeroDel}
	rows0, err := repo0.QueryAccountsForWindow(ctx, start, end)
	if err != nil || len(rows0) != 1 || len(qZeroDel.queries) != 1 {
		t.Fatalf("expected 1 active account in 1 SQL query, got len=%d queries=%d err=%v", len(rows0), len(qZeroDel.queries), err)
	}

	// 2. Two soft-deleted accounts: #10 matched in usage_logs, #20 misses direct ops and times out (57014) in Step 2c.
	//    Result MUST keep active #1 + FinOps soft-deleted #10 without failing!
	qPartial := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			switch {
			case strings.Contains(sql, "FROM (\n  (SELECT * FROM accounts"):
				return &fakePGRows{
					data: [][]any{
						{int64(1), "a1", "anthropic", "oauth", "active", 1, true, (*string)(nil), (*time.Time)(nil), (*time.Time)(nil), (*time.Time)(nil), (*string)(nil), (*time.Time)(nil), false},
						{int64(10), "del-finops", "anthropic", "oauth", "disabled", 50, false, (*string)(nil), (*time.Time)(nil), (*time.Time)(nil), (*time.Time)(nil), (*string)(nil), (*time.Time)(nil), true},
						{int64(20), "del-ops-only", "anthropic", "oauth", "disabled", 50, false, (*string)(nil), (*time.Time)(nil), (*time.Time)(nil), (*time.Time)(nil), (*string)(nil), (*time.Time)(nil), true},
					},
				}, nil
			case strings.Contains(sql, "FROM usage_logs u"):
				return &fakePGRows{data: [][]any{{int64(10)}}}, nil
			case strings.Contains(sql, "WHERE o.account_id = d.id"):
				return &fakePGRows{}, nil
			case strings.Contains(sql, "jsonb_array_elements(o.upstream_errors)"):
				return nil, &pgconn.PgError{Code: "57014", Message: "statement timeout"}
			default:
				t.Fatalf("unexpected SQL: %s", sql)
				return nil, nil
			}
		},
	}
	repoPartial := &PostgresFeatureRepo{queryer: qPartial}
	rowsP, err := repoPartial.QueryAccountsForWindow(ctx, start, end)
	if err != nil {
		t.Fatalf("Step 2c 57014 must fail-open, got err=%v", err)
	}
	if len(rowsP) != 2 || rowsP[0].ID != 1 || rowsP[1].ID != 10 || !rowsP[1].IsDeleted {
		t.Fatalf("expected active #1 + FinOps deleted #10 preserved, got %+v", rowsP)
	}
}

func TestQueryHourlyErrorsBatch_DST25hClampAndDailyAccumulation(t *testing.T) {
	ctx := context.Background()
	dayStart := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(25 * time.Hour)

	q := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if !strings.Contains(sql, "LEAST(GREATEST(FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / 3600)::INT, 0), 23)") {
				t.Fatalf("QueryHourlyErrorsBatch SQL missing DST [0,23] clamp:\n%s", sql)
			}
			return &fakePGRows{
				data: [][]any{
					{int64(1), 23, int64(3), int64(0), int64(0), int64(3), int64(1), int64(0), int64(0), int64(2), int64(0), int64(0)},
					{int64(1), 24, int64(4), int64(0), int64(0), int64(4), int64(2), int64(0), int64(0), int64(2), int64(0), int64(0)},
				},
			}, nil
		},
	}
	repo := &PostgresFeatureRepo{queryer: q}
	errsMap, err := repo.QueryHourlyErrorsBatch(ctx, []int64{1}, dayStart, dayEnd, true, true)
	if err != nil {
		t.Fatalf("QueryHourlyErrorsBatch failed: %v", err)
	}
	if len(errsMap[1]) != 2 || errsMap[1][1].HourIdx != 23 {
		t.Fatalf("expected hour_idx=24 clamped to 23, got %+v", errsMap[1])
	}

	// BuildDailyReport must accumulate BOTH hour 23 rows (and raw hour_idx=24 if passed directly!) into hour 23.
	rep := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-11-01",
		Timezone:             "UTC",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  dayEnd.Add(time.Hour),
		OpsMonitoringEnabled: true,
		Config:               telemetry.DefaultConfig(),
		Accounts:             []telemetry.AccountRuntimeRow{{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true}},
		HourlyErrors: map[int64][]HourlyErrorRow{
			1: {
				{AccountID: 1, HourIdx: 23, ErrorCount: 3, ClientVisibleErrorCount: 3, Error5xxCount: 3},
				{AccountID: 1, HourIdx: 24, ErrorCount: 4, ClientVisibleErrorCount: 4, ErrorTimeoutCount: 4},
			},
		},
	})
	if len(rep.Accounts) != 1 || rep.Accounts[0].Hourly[23].ErrorCount != 7 || rep.Accounts[0].Totals.ErrorCount != 7 {
		t.Fatalf("DST 25th hour errors must accumulate into hour 23 (total=7), got h23=%+v totals=%+v",
			rep.Accounts[0].Hourly[23], rep.Accounts[0].Totals)
	}
}

type failingExactQuantilesRepo struct {
	*mockFeatureRepo
}

func (r *failingExactQuantilesRepo) QueryDailyModelStatsAndExactQuantiles(context.Context, []int64, time.Time, time.Time) ([]AccountModelStatsRow, []ExactUsageQuantileRow, error) {
	return nil, nil, &pgconn.PgError{Code: "57014", Message: "statement timeout"}
}

func (r *failingExactQuantilesRepo) QueryPeriodExactQuantilesBatch(context.Context, []int64, time.Time, time.Time) ([]ExactUsageQuantileRow, error) {
	return nil, &pgconn.PgError{Code: "57014", Message: "statement timeout"}
}

func TestDailyAndPeriod_ExactQuantilesDegradedFlagOnTimeout(t *testing.T) {
	dir := t.TempDir()
	store, _ := NewStore(dir)
	cfgStore, _ := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	repo := &failingExactQuantilesRepo{
		mockFeatureRepo: &mockFeatureRepo{
			opsEnabled: true,
			accounts:   []telemetry.AccountRuntimeRow{{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true}},
		},
	}
	svc := NewService(repo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	dr, err := svc.GetDailyReport(context.Background(), "2026-12-28", "UTC", true)
	if err != nil {
		t.Fatalf("GetDailyReport must fail-open on exact quantile timeout, got %v", err)
	}
	if !dr.ExactQuantilesDegraded || dr.ExactQuantilesWarning == "" {
		t.Fatalf("expected ExactQuantilesDegraded=true on DailyReport, got %+v", dr)
	}

	pr, err := svc.GetPeriodReport(context.Background(), PeriodPreset7D, "", "", "UTC", true)
	if err != nil {
		t.Fatalf("GetPeriodReport must fail-open on exact quantile timeout, got %v", err)
	}
	if !pr.ExactQuantilesDegraded || pr.ExactQuantilesWarning == "" {
		t.Fatalf("expected ExactQuantilesDegraded=true on PeriodReport, got %+v", pr)
	}
}

// -----------------------------------------------------------------------------
// AC9: GetOverview(refresh=true) Singleflight & PreviewCurve Draft Singleflight
// -----------------------------------------------------------------------------

func TestService_OverviewRefreshAndPreviewCurveDraftSingleflight(t *testing.T) {
	dir := t.TempDir()
	store, _ := NewStore(dir)
	cfgStore, _ := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))

	gate := make(chan struct{})
	entered := make(chan struct{})
	base := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1},
			{ID: 2, Name: "a2", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50},
		},
	}
	repo := &countingMetaFeatureRepo{
		mockFeatureRepo: base,
		gate:            gate,
		entered:         entered,
	}
	svc := NewService(repo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	// 1. 20 concurrent GetOverview(refresh=true) must coalesce into <=2 (strictly 1!) evaluation round.
	const nWorkers = 20
	var wg sync.WaitGroup
	errs := make(chan error, nWorkers)
	for i := 0; i < nWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true}); err != nil {
				errs <- err
			}
		}()
	}
	<-entered
	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	base.mu.Lock()
	refreshRounds := base.activeQueryCalls
	base.mu.Unlock()
	if refreshRounds > 2 {
		t.Fatalf("20 concurrent refresh=true must coalesce to <=2 DB rounds, got %d", refreshRounds)
	}

	// 2. 12 concurrent PreviewCurve calls with identical draft overrides (varying only step) coalesce into 1 DB round!
	gate2 := make(chan struct{})
	entered2 := make(chan struct{})
	repo2 := &countingMetaFeatureRepo{
		mockFeatureRepo: &mockFeatureRepo{
			opsEnabled: true,
			accounts:   base.accounts,
		},
		gate:    gate2,
		entered: entered2,
	}
	svc2 := NewService(repo2, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	var wg2 sync.WaitGroup
	errs2 := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg2.Add(1)
		stepVal := 2
		if i%2 == 1 {
			stepVal = 5
		}
		go func(st int) {
			defer wg2.Done()
			_, err := svc2.PreviewCurve(context.Background(), CurvePreviewRequest{
				AlgorithmVersion: telemetry.AlgorithmVersionV1,
				Curve:            telemetry.DefaultScoringConfig().Curve,
				Step:             st,
				AllowDurationFallback: telemetry.BoolPtr(true),
			})
			if err != nil {
				errs2 <- err
			}
		}(stepVal)
	}
	<-entered2
	time.Sleep(30 * time.Millisecond)
	close(gate2)
	wg2.Wait()
	close(errs2)
	for e := range errs2 {
		t.Fatal(e)
	}
	repo2.mockFeatureRepo.mu.Lock()
	draftRounds := repo2.mockFeatureRepo.activeQueryCalls
	repo2.mockFeatureRepo.mu.Unlock()
	if draftRounds != 1 {
		t.Fatalf("12 concurrent identical draft PreviewCurve requests must coalesce to 1 DB round, got %d", draftRounds)
	}
	// Warm previewCache hit -> 0 additional DB rounds.
	if _, err := svc2.PreviewCurve(context.Background(), CurvePreviewRequest{
		AlgorithmVersion:      telemetry.AlgorithmVersionV1,
		Curve:                 telemetry.DefaultScoringConfig().Curve,
		Step:                  2,
		AllowDurationFallback: telemetry.BoolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}
	repo2.mockFeatureRepo.mu.Lock()
	afterWarm := repo2.mockFeatureRepo.activeQueryCalls
	repo2.mockFeatureRepo.mu.Unlock()
	if afterWarm != 1 {
		t.Fatalf("warm previewCache hit must execute 0 DB rounds, got %d", afterWarm)
	}
}

// -----------------------------------------------------------------------------
// AC10: Scoring-Side Alerting Signals (Post-Apply CB, Throttled Probe, evalRes==nil, Missing Key)
// -----------------------------------------------------------------------------

func TestService_AlertingSignals_PostApplyCB_ThrottledProbe_EvalNil_MissingKey(t *testing.T) {
	dir := t.TempDir()
	store, _ := NewStore(dir)
	cfgStore, _ := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.AlgorithmVersion = telemetry.AlgorithmVersionV2
	cfg.Scoring.Scheduling.Mode = "auto"
	v2 := cfg.Scoring.EffectiveV2()
	v2.TTFTCircuitBreakConfirmTicks = 1
	v2.TTFTCircuitBreakAvgMs = 10000
	v2.TTFTCircuitBreakMinSamples = 2
	v2.TTFTCircuitBreakDisableSchedulable = telemetry.BoolPtr(true)
	v2.TTFTCircuitBreakMaxGroupDisablePct = 50
	cfg.Scoring.V2 = &v2
	_ = cfgStore.Save(cfg)

	var (
		probeCalls  atomic.Int32
		probeStatus atomic.Int32
		failSched   atomic.Bool
	)
	probeStatus.Store(http.StatusUnauthorized)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/admin/accounts") {
			probeCalls.Add(1)
			st := int(probeStatus.Load())
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(st)
			if st == http.StatusOK {
				_, _ = w.Write([]byte(`{"code":0,"data":{"items":[]}}`))
			}
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/schedulable") && failSched.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	slowTTFT := 25000
	fastTTFT := 400
	repo := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 1, Name: "stalled-1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50},
			{ID: 2, Name: "healthy-2", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1},
		},
		usageMulti: map[int64]MultiWindowUsageRow{
			1: {
				AccountID:            1,
				Short:                WindowUsageStats{SuccessCount: 5, TTFTSampleCount: 5, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowTTFT, TTFTSlowCount: 5, TTFTSlowSpanSec: 600},
				Medium:               WindowUsageStats{SuccessCount: 5, TTFTSampleCount: 5, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowTTFT},
				Long:                 WindowUsageStats{SuccessCount: 5, TTFTSampleCount: 5, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowTTFT},
				BurstSuccessCount:    5,
				BurstTTFTSampleCount: 5,
				BurstTTFTAvgMs:       &slowTTFT,
				BurstTTFTSlowCount:   5,
			},
			2: {
				AccountID:         2,
				Short:             WindowUsageStats{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: &fastTTFT, TTFTP50Ms: &fastTTFT, TTFTP95Ms: &fastTTFT},
				Medium:            WindowUsageStats{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: &fastTTFT, TTFTP50Ms: &fastTTFT, TTFTP95Ms: &fastTTFT},
				Long:              WindowUsageStats{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: &fastTTFT, TTFTP50Ms: &fastTTFT, TTFTP95Ms: &fastTTFT},
				BurstSuccessCount: 20,
			},
		},
	}

	syncClient := NewSub2APIAdminClient(srv.URL, "env-key")
	svc := NewService(repo, store, cfgStore, syncClient, slog.New(slog.NewTextHandler(io.Discard, nil)))
	obs := &captureTickObserver{}
	svc.SetTickObserver(obs)

	var isFiring atomic.Bool
	svc.SetAutoApplyFailureFiringChecker(isFiring.Load)

	// 1. Failed schedulable=false write -> CircuitBrokenByPlugin MUST remain false (never pre-set!).
	failSched.Store(true)
	dryFalse := false
	_, _ = svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &dryFalse}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	snaps := obs.list()
	if len(snaps) != 1 {
		t.Fatalf("expected 1 snapshot, got %d", len(snaps))
	}
	if snaps[0].Accounts[0].CircuitBrokenByPlugin {
		t.Fatalf("CircuitBrokenByPlugin must NOT be true when POST schedulable failed!")
	}
	if snaps[0].Accounts[0].PriorityAction != "" || snaps[0].AutoApplyHealthVerified {
		t.Fatalf("expected cleared PriorityAction and AutoApplyHealthVerified=false on failed write, got %+v", snaps[0])
	}

	// 2. Succeeded schedulable=false write -> CircuitBrokenByPlugin=true & AutoApplyHealthVerified=true!
	failSched.Store(false)
	_, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &dryFalse}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	if err != nil {
		t.Fatalf("expected success apply, got %v", err)
	}
	snaps = obs.list()
	if !snaps[1].Accounts[0].CircuitBrokenByPlugin || !snaps[1].AutoApplyHealthVerified {
		t.Fatalf("expected CircuitBrokenByPlugin=true and AutoApplyHealthVerified=true after successful write, got acc=%+v verified=%v",
			snaps[1].Accounts[0], snaps[1].AutoApplyHealthVerified)
	}

	// 3. Throttled recovery probe when auto_apply_failure is firing & Eligible==0.
	// Make all accounts healthy & unchanged (Eligible == 0).
	repo.accounts = []telemetry.AccountRuntimeRow{
		{ID: 2, Name: "healthy-2", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1},
	}
	isFiring.Store(true)
	probeStatus.Store(http.StatusUnauthorized)
	probeCalls.Store(0)

	// First Eligible==0 tick while firing -> runs 1 probe -> gets 401 -> AutoApplyError="upstream_auth_failed_401", AutoApplyHealthVerified=false.
	_, _ = svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &dryFalse}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	if probeCalls.Load() != 1 {
		t.Fatalf("expected 1 recovery probe call, got %d", probeCalls.Load())
	}
	snaps = obs.list()
	last := snaps[len(snaps)-1]
	if last.AutoApplyError != "upstream_auth_failed_401" || last.AutoApplyHTTPStatus != 401 || last.AutoApplyHealthVerified {
		t.Fatalf("expected failed probe snapshot (401), got %+v", last)
	}

	// Immediate 2nd tick within 2m throttle -> 0 extra probes, AutoApplyHealthVerified=false (no fake recovery!).
	_, _ = svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &dryFalse}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	if probeCalls.Load() != 1 {
		t.Fatalf("2nd tick within 2m must be throttled (still 1 probe), got %d", probeCalls.Load())
	}
	snaps = obs.list()
	last = snaps[len(snaps)-1]
	if last.AutoApplyHealthVerified {
		t.Fatalf("throttled Eligible==0 tick must NOT emit AutoApplyHealthVerified=true (no fake recovery)")
	}

	// Update Admin Key -> resets throttle -> next tick immediately probes, gets 200 -> AutoApplyHealthVerified=true!
	probeStatus.Store(http.StatusOK)
	if _, err := svc.SetAdminAPIKey(context.Background(), "new-good-key-1234", true); err != nil {
		t.Fatalf("SetAdminAPIKey failed: %v", err)
	}
	callsAfterSet := probeCalls.Load()
	_, _ = svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &dryFalse}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	if probeCalls.Load() != callsAfterSet+1 {
		t.Fatalf("SetAdminAPIKey must reset probe throttle so next tick probes immediately")
	}
	snaps = obs.list()
	last = snaps[len(snaps)-1]
	if !last.AutoApplyHealthVerified || last.AutoApplyError != "" {
		t.Fatalf("expected AutoApplyHealthVerified=true after successful recovery probe, got %+v", last)
	}

	// 4. DB / evaluatePool failure (evalRes == nil) on auto tick -> still emits minimal TickSnapshot!
	repo.accountsErr = errors.New("pg connection reset")
	_, err = svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &dryFalse}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	if err == nil {
		t.Fatalf("expected DB error from ApplyScheduling")
	}
	snaps = obs.list()
	last = snaps[len(snaps)-1]
	if last.Trigger != "auto" || last.Mode != "auto" || last.AutoApplyError != "auto_apply_exec_error" || last.Accounts != nil {
		t.Fatalf("expected minimal TickSnapshot when evalRes==nil, got %+v", last)
	}
	repo.accountsErr = nil

	// 5. RunHealthInspectTick when Mode=="auto" && !AutoApplyReady() -> emits admin_credential_required!
	svcNoKey := NewService(repo, store, cfgStore, NewSub2APIAdminClient(srv.URL, ""), slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, _ = svcNoKey.ClearAdminAPIKey()
	obsNoKey := &captureTickObserver{}
	svcNoKey.SetTickObserver(obsNoKey)
	if err := svcNoKey.RunHealthInspectTick(context.Background()); err != nil {
		t.Fatalf("RunHealthInspectTick failed: %v", err)
	}
	noKeySnaps := obsNoKey.list()
	if len(noKeySnaps) != 1 || noKeySnaps[0].Mode != "auto" || noKeySnaps[0].AutoApplyError != "admin_credential_required" {
		t.Fatalf("expected admin_credential_required on health_inspect in auto mode without key, got %+v", noKeySnaps)
	}
}

// -----------------------------------------------------------------------------
// QA R5 Round-2 Regression Tests: P1-4, P1-6, P1-7, P1-8, P1-9, P2-2, P2-3, P2-9
// -----------------------------------------------------------------------------

func TestP1_4_PluginDisabledAbortSkipsDiagnosticsAndResetDiagnostics(t *testing.T) {
	dir := t.TempDir()
	store, _ := NewStore(dir)
	cfgStore, _ := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.Scheduling.Mode = "auto"
	_ = cfgStore.Save(cfg)

	var enabled atomic.Bool
	enabled.Store(true)

	// Upstream probe disables the plugin mid-flight to verify post-probe re-check returns errPluginDisabled
	// with 0 TickObserver calls and 0 recordTickSuccess/recordTickFailure mutations.
	probeStarted := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/admin/accounts") {
			select {
			case <-probeStarted:
			default:
				close(probeStarted)
			}
			enabled.Store(false)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":0,"data":{"items":[]}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	repo := &mockFeatureRepo{
		opsEnabled: true,
		accounts:   []telemetry.AccountRuntimeRow{{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50}},
	}
	syncClient := NewSub2APIAdminClient(srv.URL, "env-key")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewService(repo, store, cfgStore, syncClient, logger)
	svc.SetPluginEnabled(enabled.Load)
	svc.SetAutoApplyFailureFiringChecker(func() bool { return true })
	obs := &captureTickObserver{}
	svc.SetTickObserver(obs)

	sched := NewScheduler(svc, cfgStore, logger)
	sched.SetPluginEnabled(enabled.Load)

	// Seed a prior failure on scheduler diagnostics to prove errPluginDisabled neither resets nor increments it.
	sched.recordTickFailure(time.Now().UTC().Add(-time.Minute), "upstream_unreachable")
	beforeDiag := sched.Diagnostics()
	if beforeDiag.ConsecutiveFailures != 1 {
		t.Fatalf("expected seeded ConsecutiveFailures=1, got %+v", beforeDiag)
	}

	var warned bool
	sched.runTickIfGated(context.Background(), &warned)

	select {
	case <-probeStarted:
	default:
		t.Fatalf("expected recovery probe to execute during tick")
	}
	if got := len(obs.list()); got != 0 {
		t.Fatalf("disabled mid-probe MUST emit 0 TickObserver snapshots, got %d", got)
	}
	afterDiag := sched.Diagnostics()
	if afterDiag.ConsecutiveFailures != 1 || afterDiag.LastErrorCode != "upstream_unreachable" || afterDiag.LastSuccessAt != nil {
		t.Fatalf("errPluginDisabled MUST NOT call recordTickSuccess or recordTickFailure, got %+v", afterDiag)
	}

	// ResetDiagnostics clears all counters cleanly.
	sched.ResetDiagnostics()
	resetDiag := sched.Diagnostics()
	if resetDiag.ConsecutiveFailures != 0 || resetDiag.LastErrorCode != "" || resetDiag.LastTickAt != nil || resetDiag.LastSuccessAt != nil {
		t.Fatalf("ResetDiagnostics must zero all diagnostic fields, got %+v", resetDiag)
	}

	// SetTickIntervalForTest genuinely executes >=3 real timer ticks within ~120ms.
	var tickCount atomic.Int32
	stub := &stubCountingRunner{onTick: func() { tickCount.Add(1) }}
	fastSched := NewScheduler(stub, cfgStore, logger)
	fastSched.SetPluginEnabled(func() bool { return true })
	fastSched.SetTickIntervalForTest(15 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	fastSched.Start(ctx)
	deadline := time.Now().Add(300 * time.Millisecond)
	for tickCount.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-fastSched.Done()
	if tickCount.Load() < 3 {
		t.Fatalf("SetTickIntervalForTest(15ms) expected >=3 ticks, got %d", tickCount.Load())
	}
}

type stubCountingRunner struct {
	onTick func()
}

func (r *stubCountingRunner) AutoApplyReady() bool                { return true }
func (r *stubCountingRunner) RunScheduledTick(context.Context) error { r.onTick(); return nil }
func (r *stubCountingRunner) RunHealthInspectTick(context.Context) error {
	return nil
}

func TestP1_6_PendingStateFlushFailureFailClosedAndPreserved(t *testing.T) {
	dir := t.TempDir()
	store, _ := NewStore(dir)
	cfgStore, _ := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.AlgorithmVersion = telemetry.AlgorithmVersionV2
	cfg.Scoring.Scheduling.Mode = "auto"
	v2 := cfg.Scoring.EffectiveV2()
	v2.TTFTCircuitBreakConfirmTicks = 1
	v2.TTFTCircuitBreakAvgMs = 10000
	v2.TTFTCircuitBreakMinSamples = 2
	v2.TTFTCircuitBreakDisableSchedulable = telemetry.BoolPtr(true)
	v2.TTFTCircuitBreakMaxGroupDisablePct = 50
	cfg.Scoring.V2 = &v2
	_ = cfgStore.Save(cfg)

	slowTTFT := 25000
	fastTTFT := 400
	repo := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 1, Name: "stalled-1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50},
			{ID: 2, Name: "healthy-2", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1},
		},
		usageMulti: map[int64]MultiWindowUsageRow{
			1: {
				AccountID:            1,
				Short:                WindowUsageStats{SuccessCount: 5, TTFTSampleCount: 5, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowTTFT, TTFTSlowCount: 5, TTFTSlowSpanSec: 600},
				Medium:               WindowUsageStats{SuccessCount: 5, TTFTSampleCount: 5, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowTTFT},
				Long:                 WindowUsageStats{SuccessCount: 5, TTFTSampleCount: 5, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowTTFT},
				BurstSuccessCount:    5,
				BurstTTFTSampleCount: 5,
				BurstTTFTAvgMs:       &slowTTFT,
				BurstTTFTSlowCount:   5,
			},
			2: {
				AccountID:         2,
				Short:             WindowUsageStats{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: &fastTTFT, TTFTP50Ms: &fastTTFT, TTFTP95Ms: &fastTTFT},
				Medium:            WindowUsageStats{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: &fastTTFT, TTFTP50Ms: &fastTTFT, TTFTP95Ms: &fastTTFT},
				Long:              WindowUsageStats{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: &fastTTFT, TTFTP50Ms: &fastTTFT, TTFTP95Ms: &fastTTFT},
				BurstSuccessCount: 20,
			},
		},
	}

	var execCalls atomic.Int32
	syncClient := &recordingPlanSyncClient{
		onPlan: func([]PriorityChangePlan) { execCalls.Add(1) },
	}
	svc := NewService(repo, store, cfgStore, syncClient, slog.New(slog.NewTextHandler(io.Discard, nil)))
	obs := &captureTickObserver{}
	svc.SetTickObserver(obs)

	// Tick 1: Sub2API circuit-breaks account 1, then SaveState fails with ENOSPC -> pendingState holds CircuitBrokenByPlugin=true!
	store.testSaveStateHook = func() error { return syscall.ENOSPC }
	dryFalse := false
	rec1, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &dryFalse}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	if err != nil || rec1 == nil {
		t.Fatalf("Tick 1 expected post-write warning record, got rec=%+v err=%v", rec1, err)
	}
	if execCalls.Load() != 1 {
		t.Fatalf("Tick 1 expected 1 Sub2API write call, got %d", execCalls.Load())
	}
	pending1, _, ok := svc.persistHealth.PendingState()
	if !ok || !pending1.Accounts["1"].CircuitBrokenByPlugin {
		t.Fatalf("Tick 1 must hold pendingState with Account 1 CircuitBrokenByPlugin=true, got ok=%v state=%+v", ok, pending1)
	}

	// Tick 2: CheckWritable (4 KiB probe) SUCCEEDS, but SaveState (larger state.json) STILL fails ENOSPC!
	// Both auto ApplyScheduling and live RollbackScheduling MUST fail-closed with 0 Sub2API writes and preserve pendingState!
	rec2, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &dryFalse}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	if rec2 != nil || !errors.Is(err, ErrPersistenceUnavailable) {
		t.Fatalf("Tick 2 pending flush failure MUST fail-closed with ErrPersistenceUnavailable, got rec=%+v err=%v", rec2, err)
	}
	if execCalls.Load() != 1 {
		t.Fatalf("Tick 2 pending flush failure MUST perform 0 Sub2API writes, got %d", execCalls.Load())
	}
	snaps := obs.list()
	lastSnap := snaps[len(snaps)-1]
	if lastSnap.AutoApplyError != "persistence_precheck_failed" && lastSnap.AutoApplyError != "persistence_save_failed" {
		t.Fatalf("Tick 2 must notify auto_apply_failure persistence error, got %+v", lastSnap)
	}

	// RollbackScheduling Step A must ALSO fail-closed with 0 Sub2API writes and preserve pendingState!
	_, rbErr := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
		RunID:  rec1.RunID,
		DryRun: &dryFalse,
	}, ForwardedAuth{AuthType: "api_key"})
	if !errors.Is(rbErr, ErrPersistenceUnavailable) {
		t.Fatalf("RollbackScheduling Step A pending flush failure MUST fail-closed with ErrPersistenceUnavailable, got %v", rbErr)
	}
	if execCalls.Load() != 1 {
		t.Fatalf("RollbackScheduling Step A failure MUST perform 0 Sub2API writes, got %d", execCalls.Load())
	}
	pendingAfter, _, okAfter := svc.persistHealth.PendingState()
	if !okAfter || !pendingAfter.Accounts["1"].CircuitBrokenByPlugin {
		t.Fatalf("pendingState with CircuitBrokenByPlugin=true MUST be preserved intact, got ok=%v state=%+v", okAfter, pendingAfter)
	}

	// Tick 3: Disk recovers -> pendingState flushes cleanly and persists CircuitBrokenByPlugin=true!
	store.testSaveStateHook = nil
	repo.accounts[0].Schedulable = false // reflects Sub2API state from Tick 1
	if _, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &dryFalse}, ForwardedAuth{AuthType: "scheduler"}, "auto"); err != nil {
		t.Fatalf("Tick 3 recovery failed: %v", err)
	}
	diskState := store.LoadStateDetailed()
	if diskState.Degraded || !diskState.State.Accounts["1"].CircuitBrokenByPlugin {
		t.Fatalf("expected flushed disk state to retain Account 1 CircuitBrokenByPlugin=true, got %+v", diskState)
	}
}

func TestP1_7_DryRunStateLoadDegradedSelfHealsOnHealthyReload(t *testing.T) {
	dir := t.TempDir()
	store, _ := NewStore(dir)
	cfgStore, _ := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.Scheduling.Mode = "dry_run"
	_ = cfgStore.Save(cfg)

	repo := &mockFeatureRepo{
		opsEnabled: true,
		accounts:   []telemetry.AccountRuntimeRow{{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50}},
	}
	svc := NewService(repo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	// 1. Transient EMFILE on dry_run health inspect -> enters state_load_degraded safe guard.
	store.testLoadStateHook = func() (StateLoadResult, bool) {
		return StateLoadResult{
			State:      emptyScoringState(),
			Outcome:    StateLoadDegraded,
			Degraded:   true,
			PrimaryErr: syscall.EMFILE,
		}, true
	}
	if err := svc.RunHealthInspectTick(context.Background()); err != nil {
		t.Fatalf("RunHealthInspectTick failed: %v", err)
	}
	ph := svc.PersistenceHealth()
	if !ph.StateLoadDegraded || ph.StateHealthy || !ph.SafeGuardActive || ph.SafeGuardReason != "state_load_degraded" {
		t.Fatalf("expected degraded state after EMFILE, got %+v", ph)
	}

	// 2. Transient EMFILE clears -> next read-only dry_run tick MUST fully self-heal!
	store.testLoadStateHook = nil
	if err := svc.RunHealthInspectTick(context.Background()); err != nil {
		t.Fatalf("RunHealthInspectTick after recovery failed: %v", err)
	}
	ph = svc.PersistenceHealth()
	if ph.StateLoadDegraded || !ph.StateHealthy || ph.SafeGuardActive || ph.SafeGuardReason != "" || ph.ConsecutiveErrors != 0 || ph.LastErrorCode != "" || ph.LastErrorOp != "" {
		t.Fatalf("expected dry_run RecordStateLoadHealthy to self-heal state_load_degraded, got %+v", ph)
	}

	// 3. Contrast: real write failure (state_save_failed) MUST NOT be cleared by RecordStateLoadHealthy!
	svc.persistHealth.RecordStateSaveFailure(syscall.ENOSPC, time.Now().UTC(), &ScoringStateFile{SchemaVersion: 1}, store.PurgeGen())
	svc.persistHealth.RecordStateLoadHealthy()
	phWrite := svc.PersistenceHealth()
	if phWrite.StateHealthy || !phWrite.SafeGuardActive || phWrite.SafeGuardReason != "state_save_failed" || !phWrite.PendingStateDirty {
		t.Fatalf("RecordStateLoadHealthy must NOT clear real state_save_failed safe guard, got %+v", phWrite)
	}
}

func TestP1_8_PreWriteFailClosedAndSafeGuardBlockedEmitZeroFalseCircuitBreak(t *testing.T) {
	dir := t.TempDir()
	store, _ := NewStore(dir)
	cfgStore, _ := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.AlgorithmVersion = telemetry.AlgorithmVersionV2
	cfg.Scoring.Scheduling.Mode = "auto"
	v2 := cfg.Scoring.EffectiveV2()
	v2.TTFTCircuitBreakConfirmTicks = 1
	v2.TTFTCircuitBreakAvgMs = 10000
	v2.TTFTCircuitBreakMinSamples = 2
	v2.TTFTCircuitBreakDisableSchedulable = telemetry.BoolPtr(true)
	v2.TTFTCircuitBreakMaxGroupDisablePct = 50
	cfg.Scoring.V2 = &v2
	_ = cfgStore.Save(cfg)

	slowTTFT := 25000
	fastTTFT := 400
	repo := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 1, Name: "stalled-1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50},
			{ID: 2, Name: "healthy-2", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1},
		},
		usageMulti: map[int64]MultiWindowUsageRow{
			1: {
				AccountID:            1,
				Short:                WindowUsageStats{SuccessCount: 5, TTFTSampleCount: 5, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowTTFT, TTFTSlowCount: 5, TTFTSlowSpanSec: 600},
				Medium:               WindowUsageStats{SuccessCount: 5, TTFTSampleCount: 5, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowTTFT},
				Long:                 WindowUsageStats{SuccessCount: 5, TTFTSampleCount: 5, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowTTFT},
				BurstSuccessCount:    5,
				BurstTTFTSampleCount: 5,
				BurstTTFTAvgMs:       &slowTTFT,
				BurstTTFTSlowCount:   5,
			},
			2: {
				AccountID:         2,
				Short:             WindowUsageStats{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: &fastTTFT, TTFTP50Ms: &fastTTFT, TTFTP95Ms: &fastTTFT},
				Medium:            WindowUsageStats{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: &fastTTFT, TTFTP50Ms: &fastTTFT, TTFTP95Ms: &fastTTFT},
				Long:              WindowUsageStats{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: &fastTTFT, TTFTP50Ms: &fastTTFT, TTFTP95Ms: &fastTTFT},
				BurstSuccessCount: 20,
			},
		},
	}

	syncClient := &recordingPlanSyncClient{}
	svc := NewService(repo, store, cfgStore, syncClient, slog.New(slog.NewTextHandler(io.Discard, nil)))
	obs := &captureTickObserver{}
	svc.SetTickObserver(obs)
	dryFalse := false

	// Case A: Step C pre-write fail-closed (rec == nil) -> 0 Sub2API writes, MUST clear PriorityAction & HysteresisStatus!
	store.testCheckWritableHook = func() error { return syscall.ENOSPC }
	_, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &dryFalse}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	if !errors.Is(err, ErrPersistenceUnavailable) {
		t.Fatalf("Case A expected ErrPersistenceUnavailable, got %v", err)
	}
	snaps := obs.list()
	if len(snaps) != 1 || len(snaps[0].Accounts) != 2 {
		t.Fatalf("Case A expected 1 snapshot with 2 accounts, got %+v", snaps)
	}
	for _, acc := range snaps[0].Accounts {
		if acc.CircuitBrokenByPlugin || acc.PriorityAction != "" || acc.HysteresisStatus != "" {
			t.Fatalf("Case A (rec==nil) MUST emit zero circuit-break flags, got acc=%+v", acc)
		}
	}

	// Case B: Disk recovers -> SafeGuard is active during probe tick, Step D strips TargetSchedulable=false
	// (only priority demote applies, ch.NewSchedulable == nil) -> MUST NOT emit PriorityAction="circuit_break" or HysteresisStatus="circuit_broken"!
	store.testCheckWritableHook = nil
	recB, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &dryFalse}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	if err != nil || recB == nil {
		t.Fatalf("Case B probe recovery tick failed: rec=%+v err=%v", recB, err)
	}
	snaps = obs.list()
	if len(snaps) != 2 {
		t.Fatalf("Case B expected 2nd snapshot, got %d", len(snaps))
	}
	acc1 := snaps[1].Accounts[0]
	if acc1.CircuitBrokenByPlugin || acc1.PriorityAction != "" || acc1.HysteresisStatus != "" {
		t.Fatalf("Case B (safe-guard blocked CB) MUST emit zero circuit-break flags, got acc=%+v", acc1)
	}
}

type toggleExactQuantilesRepo struct {
	*mockFeatureRepo
	fail atomic.Bool
}

func (r *toggleExactQuantilesRepo) QueryDailyModelStatsAndExactQuantiles(context.Context, []int64, time.Time, time.Time) ([]AccountModelStatsRow, []ExactUsageQuantileRow, error) {
	if r.fail.Load() {
		return nil, nil, &pgconn.PgError{Code: "57014", Message: "statement timeout"}
	}
	return []AccountModelStatsRow{}, []ExactUsageQuantileRow{}, nil
}

func TestP1_9_ExactQuantilesDegradedNeverFinalizedCachedAndAutoHeals(t *testing.T) {
	dir := t.TempDir()
	store, _ := NewStore(dir)
	cfgStore, _ := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	cfg := cfgStore.Get()
	cfg.Scoring.Daily.DefaultTimezone = "UTC"
	_ = cfgStore.Save(cfg)

	repo := &toggleExactQuantilesRepo{
		mockFeatureRepo: &mockFeatureRepo{
			opsEnabled: true,
			accounts:   []telemetry.AccountRuntimeRow{{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true}},
		},
	}
	svc := NewService(repo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.nowFunc = func() time.Time { return time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC) }

	// 1. Historical finalized day computed while exact quantiles time out -> MUST NOT be persisted to disk!
	repo.fail.Store(true)
	dr1, err := svc.GetDailyReport(context.Background(), "2026-12-20", "UTC", false)
	if err != nil {
		t.Fatalf("GetDailyReport degraded failed: %v", err)
	}
	if !dr1.ExactQuantilesDegraded || !dr1.IsFinalized {
		t.Fatalf("expected degraded finalized historical report, got %+v", dr1)
	}
	if _, found, _ := store.LoadDailyReport("2026-12-20", "UTC"); found {
		t.Fatalf("degraded historical report MUST NOT be written to disk cache")
	}

	// 2. Seed a legacy degraded finalized report on disk -> loadMatchingDailyCache MUST treat it as miss and heal it!
	if err := store.SaveDailyReport(dr1, 90); err != nil {
		t.Fatalf("seed legacy degraded cache: %v", err)
	}
	repo.fail.Store(false)
	dr2, err := svc.GetDailyReport(context.Background(), "2026-12-20", "UTC", false)
	if err != nil {
		t.Fatalf("GetDailyReport heal failed: %v", err)
	}
	if dr2.CacheHit || dr2.ExactQuantilesDegraded {
		t.Fatalf("legacy degraded disk cache must miss and recompute clean report, got CacheHit=%v Degraded=%v", dr2.CacheHit, dr2.ExactQuantilesDegraded)
	}

	// 3. Subsequent call hits the healed clean finalized cache!
	dr3, err := svc.GetDailyReport(context.Background(), "2026-12-20", "UTC", false)
	if err != nil {
		t.Fatalf("GetDailyReport cached hit failed: %v", err)
	}
	if !dr3.CacheHit || dr3.ExactQuantilesDegraded {
		t.Fatalf("expected healed finalized disk cache hit, got CacheHit=%v Degraded=%v", dr3.CacheHit, dr3.ExactQuantilesDegraded)
	}
}

func TestP2_2_RollbackZeroMutationsDoesNotClearSafeGuard(t *testing.T) {
	dir := t.TempDir()
	store, _ := NewStore(dir)
	cfgStore, _ := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	if err := store.AppendAudit(PriorityAuditRecord{
		RunID:   "apply-rb-p22",
		Trigger: "auto",
		DryRun:  false,
		Changes: []PriorityApplyChange{
			{AccountID: 1, AccountName: "a1", OldPriority: 50, NewPriority: 10, PriorityDelta: -40, Status: "applied"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Upstream fails rollback PUT so len(mutatedChanges) == 0 (SaveStateIfGen is never executed).
	failingClient := &mockAlertSyncClient{failErr: errors.New("upstream 500")}
	failingClient.hasDefault.Store(true)
	svc := NewService(&mockFeatureRepo{opsEnabled: true}, store, cfgStore, failingClient, slog.New(slog.NewTextHandler(io.Discard, nil)))

	// Put persistence health in safe_guard_active (audit failure, no pendingState).
	svc.persistHealth.RecordAuditAppendFailure(syscall.ENOSPC, time.Now().UTC())
	if !svc.PersistenceHealth().SafeGuardActive {
		t.Fatalf("expected SafeGuardActive=true before rollback")
	}

	dryFalse := false
	resp, _ := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
		RunID:  "apply-rb-p22",
		DryRun: &dryFalse,
	}, ForwardedAuth{AuthType: "api_key"})
	if resp == nil || resp.Summary.Applied != 0 || resp.Summary.PartialFailed != 0 {
		t.Fatalf("expected 0 mutated changes, got resp=%+v", resp)
	}
	if !svc.PersistenceHealth().SafeGuardActive {
		t.Fatalf("RollbackScheduling with 0 mutated changes MUST NOT clear SafeGuardActive!")
	}
}

func TestP2_3_RecoveryProbeFailureReturnsErrorAndIncrementsSchedulerFailures(t *testing.T) {
	dir := t.TempDir()
	store, _ := NewStore(dir)
	cfgStore, _ := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.Scheduling.Mode = "auto"
	_ = cfgStore.Save(cfg)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/admin/accounts") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	repo := &mockFeatureRepo{
		opsEnabled: true,
		accounts:   []telemetry.AccountRuntimeRow{{ID: 1, Name: "healthy-1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50}},
	}
	syncClient := NewSub2APIAdminClient(srv.URL, "bad-key")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewService(repo, store, cfgStore, syncClient, logger)
	svc.SetPluginEnabled(func() bool { return true })
	svc.SetAutoApplyFailureFiringChecker(func() bool { return true })
	obs := &captureTickObserver{}
	svc.SetTickObserver(obs)

	sched := NewScheduler(svc, cfgStore, logger)
	sched.SetPluginEnabled(func() bool { return true })

	var warned bool
	sched.runTickIfGated(context.Background(), &warned)

	// Observer still received the probe error snapshot so alerting keeps firing.
	snaps := obs.list()
	if len(snaps) != 1 || snaps[0].AutoApplyError != "upstream_auth_failed_401" {
		t.Fatalf("expected probe failure TickSnapshot, got %+v", snaps)
	}
	// Scheduler recorded failure instead of falsely recording success!
	diag := sched.Diagnostics()
	if diag.ConsecutiveFailures != 1 || diag.LastErrorCode != "upstream_auth_failed_401" || diag.LastSuccessAt != nil {
		t.Fatalf("probe failure MUST increment Scheduler consecutiveFailures (not recordTickSuccess), got %+v", diag)
	}
}

func TestP2_9_SetAdminAPIKeyPurgeAllRaceAndUngroupedPlatformSnapshotRefresh(t *testing.T) {
	// Part A: SetAdminAPIKey racing with PurgeAll() while VerifyAdminAPIKey is in flight.
	verifyEntered := make(chan struct{})
	verifyRelease := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-verifyEntered:
		default:
			close(verifyEntered)
		}
		<-verifyRelease
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":0,"data":{"items":[]}}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	store, _ := NewStore(dir)
	cfgStore, _ := telemetry.NewConfigStore(filepath.Join(dir, "config.json"))
	syncClient := NewSub2APIAdminClient(srv.URL, "")
	svc := NewService(&mockFeatureRepo{opsEnabled: true}, store, cfgStore, syncClient, slog.New(slog.NewTextHandler(io.Discard, nil)))

	errCh := make(chan error, 1)
	go func() {
		_, err := svc.SetAdminAPIKey(context.Background(), "racing-ui-key-9999", true)
		errCh <- err
	}()
	<-verifyEntered
	if err := svc.PurgeAll(); err != nil {
		t.Fatalf("PurgeAll failed: %v", err)
	}
	close(verifyRelease)

	if err := <-errCh; !errors.Is(err, ErrStorePurged) {
		t.Fatalf("SetAdminAPIKey raced by PurgeAll must fail with ErrStorePurged, got %v", err)
	}
	if st := svc.GetAdminKeyStatus(); st.Configured || st.UIConfigured {
		t.Fatalf("SetAdminAPIKey must NOT resurrect runtime key after PurgeAll, got %+v", st)
	}

	// Part B: buildAutoTickSnapshot refreshes ungrouped platform capacity counts even when groupsByID == nil.
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	evalRes := &poolEvalResult{
		scCfg:      telemetry.DefaultScoringConfig(),
		opsEnabled: true,
		groupsByID: nil, // ungrouped platform
		alertAccounts: []AccountAlertSignal{
			{AccountID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true},
		},
		alertGroups: []GroupCapacitySignal{
			{GroupKey: "platform:anthropic", DisplayName: "Platform:anthropic", TotalActiveAccounts: 1, AvailableAccounts: 1},
		},
	}
	f := false
	rec := &PriorityAuditRecord{
		RunID: "apply-ungrouped",
		Summary: PriorityAuditSummary{Eligible: 1, Applied: 1},
		Changes: []PriorityApplyChange{
			{AccountID: 1, Status: "applied", NewSchedulable: &f},
		},
	}
	snap := buildAutoTickSnapshot(now, evalRes, rec, nil, false)
	if len(snap.Groups) != 1 || snap.Groups[0].GroupKey != "platform:anthropic" || snap.Groups[0].AvailableAccounts != 0 || snap.Groups[0].CircuitBrokenAccounts != 1 {
		t.Fatalf("expected ungrouped platform:anthropic group counts refreshed (avail=0, cb=1), got %+v", snap.Groups)
	}
}
