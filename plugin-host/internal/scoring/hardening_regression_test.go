package scoring

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

// -----------------------------------------------------------------------------
// 1. CanaryStartedAt sticky-slot regressions (IsPinned & Changed==false paths)
// -----------------------------------------------------------------------------

func TestV2Controller_IsPinnedClearsCanaryAndExploreSlots(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	started := now.Add(-5 * time.Minute)
	sc := telemetry.DefaultScoringConfig()
	sc.AlgorithmVersion = telemetry.AlgorithmVersionV2

	prev := AccountScoringState{
		AccountID:              101,
		CanaryStartedAt:        &started,
		CanaryFromCircuitBreak: true,
		CanaryBaselineSucc:     10,
		CanaryBaselineHardErrs: 2,
		ExploreStartedAt:       &started,
		ExploreBaselineSucc:    5,
		ExploreBaselineHardErrs: 1,
		PendingDwellTicks:      2,
	}

	out, next := ApplyV2Control(V2ControlInput{
		AccountID:       101,
		CurrentPriority: 150,
		Assignment:      V2TierAssignment{Tier: TierStandby, TargetPriority: 50},
		IsPinned:        true,
		Schedulable:     true,
	}, prev, sc, now)

	if out.Hysteresis.Changed {
		t.Fatalf("expected pinned Changed=false, got true")
	}
	if out.Hysteresis.PriorityAction != PriorityActionPinned {
		t.Fatalf("expected PriorityActionPinned, got %q", out.Hysteresis.PriorityAction)
	}
	if out.ConsumedSlot {
		t.Fatalf("expected pinned account not to consume a canary slot")
	}
	if next.CanaryStartedAt != nil {
		t.Fatalf("expected CanaryStartedAt cleared on IsPinned, got %v", next.CanaryStartedAt)
	}
	if next.CanaryFromCircuitBreak {
		t.Fatalf("expected CanaryFromCircuitBreak cleared on IsPinned")
	}
	if next.ExploreStartedAt != nil {
		t.Fatalf("expected ExploreStartedAt cleared on IsPinned, got %v", next.ExploreStartedAt)
	}
}

func TestV2Pipeline_CanaryStartedAtClearedWhenChangedFalseAndDoesNotWedgeGroupSlot(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	t.Run("completed canary with identical priority clears slot for peer", func(t *testing.T) {
		svc, repo, syncClient, store, cfgStore := newTestServiceHarness(t)
		syncClient.hasDefaultKey = true
		svc.nowFunc = func() time.Time { return now }

		cfg := cfgStore.Get()
		sc := cfg.EffectiveScoring()
		sc.AlgorithmVersion = telemetry.AlgorithmVersionV2
		sc.Scheduling.Mode = "auto"
		v2 := sc.EffectiveV2()
		v2.MaxCanariesPerGroup = 1
		sc.V2 = &v2
		cfg.Scoring = &sc
		if err := cfgStore.Save(cfg); err != nil {
			t.Fatal(err)
		}

		p50 := 500
		p95 := 900
		// Account 101 is mid-canary, already at Standby priority (50) and just hit >=3 clean successes
		// -> canary succeeds with promoteP=50 == currP (Changed == false!).
		// Account 102 is quarantined (P=600) and waiting for the group's single canary slot.
		repo.accounts = []telemetry.AccountRuntimeRow{
			{ID: 100, Name: "primary-100", Platform: "anthropic", Status: "active", Priority: 1, Schedulable: true},
			{ID: 101, Name: "canary-101", Platform: "anthropic", Status: "active", Priority: 50, Schedulable: true},
			{ID: 102, Name: "quarantine-102", Platform: "anthropic", Status: "active", Priority: 600, Schedulable: true},
		}
		repo.usageMulti = map[int64]MultiWindowUsageRow{
			100: {
				AccountID: 100,
				Short:     WindowUsageStats{SuccessCount: 40, TTFTSampleCount: 40, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
				Medium:    WindowUsageStats{SuccessCount: 150, TTFTSampleCount: 150, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
				Long:      WindowUsageStats{SuccessCount: 400, TTFTSampleCount: 400, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
			},
			101: {
				AccountID: 101,
				Short:     WindowUsageStats{SuccessCount: 4, TTFTSampleCount: 4, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
				Medium:    WindowUsageStats{SuccessCount: 4, TTFTSampleCount: 4, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
				Long:      WindowUsageStats{SuccessCount: 14, TTFTSampleCount: 14, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
			},
			102: {
				AccountID: 102,
				Long:      WindowUsageStats{SuccessCount: 2, TTFTSampleCount: 2, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
			},
		}
		repo.errorsMulti = map[int64]MultiWindowErrorRow{
			102: {
				AccountID: 102,
				Long:      WindowErrorStats{ErrorCount: 12, ClientVisibleErrorCount: 12, Error5xxCount: 12},
			},
		}

		canaryStart := now.Add(-5 * time.Minute)
		demotedLongAgo := now.Add(-2 * time.Hour)
		if err := store.SaveState(ScoringStateFile{
			UpdatedAt:          now.Add(-time.Minute),
			ScoringProfileHash: sc.ScoringProfileHash(),
			Accounts: map[string]AccountScoringState{
				"101": {
					AccountID:              101,
					HasEMA:                 true,
					EMAScore:               80,
					LastProjectedPriority:  50,
					CanaryStartedAt:        &canaryStart,
					CanaryFromCircuitBreak: true, // forces promoteP = tiers.Standby (50) == currP => Changed=false
					CanaryBaselineSucc:     10,
					CanaryBaselineHardErrs: 0,
					LastSeenActiveAt:       &canaryStart,
				},
				"102": {
					AccountID:             102,
					HasEMA:                true,
					EMAScore:              20,
					LastProjectedPriority: 600,
					DemotedSince:          &demotedLongAgo,
					LastSeenActiveAt:      &canaryStart,
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		live := false
		if _, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &live}, ForwardedAuth{AuthType: "scheduler"}, "auto"); err != nil {
			t.Fatalf("Tick 1 ApplyScheduling: %v", err)
		}

		st1, err := store.LoadState()
		if err != nil {
			t.Fatalf("LoadState after tick 1: %v", err)
		}
		if st1.Accounts["101"].CanaryStartedAt != nil {
			t.Fatalf("expected account 101 CanaryStartedAt cleared in obsState when Changed=false, got %v", st1.Accounts["101"].CanaryStartedAt)
		}
		if st1.Accounts["101"].CanaryFromCircuitBreak {
			t.Fatalf("expected account 101 CanaryFromCircuitBreak cleared in obsState")
		}

		// Tick 2: group canary slot MUST now be free so quarantined peer 102 can start canary!
		svc.nowFunc = func() time.Time { return now.Add(time.Minute) }
		rec2, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &live}, ForwardedAuth{AuthType: "scheduler"}, "auto")
		if err != nil {
			t.Fatalf("Tick 2 ApplyScheduling: %v", err)
		}
		st2, err := store.LoadState()
		if err != nil {
			t.Fatalf("LoadState after tick 2: %v", err)
		}
		if st2.Accounts["102"].CanaryStartedAt == nil {
			t.Fatalf("expected peer 102 to acquire freed canary slot on tick 2, changes=%+v state=%+v", rec2.Changes, st2.Accounts["102"])
		}
	})

	t.Run("aborted, expired, and pinned mid-canary with Changed=false all clear CanaryStartedAt", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			accPrio     int
			startedAgo  time.Duration
			pinAccount  bool
			burstHard   int64
			wantFailCnt int
			wantCDSet   bool
		}{
			{
				name:        "aborted at quarantine prio",
				accPrio:     600,
				startedAgo:  3 * time.Minute,
				burstHard:   2,
				wantFailCnt: 1,
				wantCDSet:   true,
			},
			{
				name:        "expired idle at quarantine prio",
				accPrio:     600,
				startedAgo:  25 * time.Minute,
				wantFailCnt: 0,
				wantCDSet:   true,
			},
			{
				name:        "pinned mid-canary",
				accPrio:     150,
				startedAgo:  3 * time.Minute,
				pinAccount:  true,
				wantFailCnt: 0,
				wantCDSet:   false,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				svc, repo, syncClient, store, cfgStore := newTestServiceHarness(t)
				syncClient.hasDefaultKey = true
				svc.nowFunc = func() time.Time { return now }

				cfg := cfgStore.Get()
				sc := cfg.EffectiveScoring()
				sc.AlgorithmVersion = telemetry.AlgorithmVersionV2
				sc.Scheduling.Mode = "auto"
				if tc.pinAccount {
					sc.Scheduling.PinnedAccountIDs = []int64{101}
				}
				cfg.Scoring = &sc
				if err := cfgStore.Save(cfg); err != nil {
					t.Fatal(err)
				}

				repo.accounts = []telemetry.AccountRuntimeRow{
					{ID: 101, Name: "canary-101", Platform: "anthropic", Status: "active", Priority: tc.accPrio, Schedulable: true},
				}
				repo.usageMulti = map[int64]MultiWindowUsageRow{}
				repo.errorsMulti = map[int64]MultiWindowErrorRow{}
				if tc.burstHard > 0 {
					repo.errorsMulti[101] = MultiWindowErrorRow{
						AccountID:           101,
						Short:               WindowErrorStats{ErrorCount: tc.burstHard, ClientVisibleErrorCount: tc.burstHard, Error5xxCount: tc.burstHard},
						Long:                WindowErrorStats{ErrorCount: tc.burstHard, ClientVisibleErrorCount: tc.burstHard, Error5xxCount: tc.burstHard},
						BurstHardErrorCount: tc.burstHard,
					}
				}

				canaryStart := now.Add(-tc.startedAgo)
				if err := store.SaveState(ScoringStateFile{
					UpdatedAt:          now.Add(-time.Minute),
					ScoringProfileHash: sc.ScoringProfileHash(),
					Accounts: map[string]AccountScoringState{
						"101": {
							AccountID:              101,
							HasEMA:                 true,
							EMAScore:               40,
							LastProjectedPriority:  tc.accPrio,
							CanaryStartedAt:        &canaryStart,
							CanaryBaselineSucc:     0,
							CanaryBaselineHardErrs: 0,
							LastSeenActiveAt:       &canaryStart,
						},
					},
				}); err != nil {
					t.Fatal(err)
				}

				live := false
				if _, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &live}, ForwardedAuth{AuthType: "scheduler"}, "auto"); err != nil {
					t.Fatalf("ApplyScheduling: %v", err)
				}

				st, err := store.LoadState()
				if err != nil {
					t.Fatalf("LoadState: %v", err)
				}
				accSt := st.Accounts["101"]
				if accSt.CanaryStartedAt != nil {
					t.Fatalf("expected CanaryStartedAt cleared, got %v", accSt.CanaryStartedAt)
				}
				if accSt.CanaryFailCount != tc.wantFailCnt {
					t.Fatalf("expected CanaryFailCount=%d, got %d", tc.wantFailCnt, accSt.CanaryFailCount)
				}
				if tc.wantCDSet && accSt.CanaryCooldownUntil == nil {
					t.Fatalf("expected CanaryCooldownUntil to be persisted")
				}
			})
		}
	})
}

// -----------------------------------------------------------------------------
// 2. state.json durability & state.json.bak recovery
// -----------------------------------------------------------------------------

func TestStore_StateBackupRecoveryOnCorruptStateJSON(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	cbAt := now.Add(-10 * time.Minute)
	resumeAt := now.Add(50 * time.Minute)

	state1 := ScoringStateFile{
		UpdatedAt: now.Add(-5 * time.Minute),
		Accounts: map[string]AccountScoringState{
			"101": {
				AccountID:             101,
				EMAScore:              25.0,
				HasEMA:                true,
				LastProjectedPriority: 600,
				CircuitBrokenByPlugin: true,
				CircuitBrokenAt:       &cbAt,
				CircuitBreakResumeAt:  &resumeAt,
				CircuitBreakReason:    "severe_ttft_avg_circuit_break",
				LastSeenActiveAt:      &now,
			},
		},
	}
	if err := st.SaveState(state1); err != nil {
		t.Fatalf("SaveState 1: %v", err)
	}

	// Second save rotates state1 into state.json.bak before overwriting state.json.
	state2 := ScoringStateFile{
		UpdatedAt: now,
		Accounts: map[string]AccountScoringState{
			"101": {
				AccountID:             101,
				EMAScore:              24.0,
				HasEMA:                true,
				LastProjectedPriority: 600,
				CircuitBrokenByPlugin: true,
				CircuitBrokenAt:       &cbAt,
				CircuitBreakResumeAt:  &resumeAt,
				CircuitBreakReason:    "severe_ttft_avg_circuit_break",
				LastSeenActiveAt:      &now,
			},
		},
	}
	if err := st.SaveState(state2); err != nil {
		t.Fatalf("SaveState 2: %v", err)
	}
	if _, err := os.Stat(st.StateBackupPath()); err != nil {
		t.Fatalf("expected state.json.bak to exist after second SaveState: %v", err)
	}

	// Simulate truncated/corrupted primary state.json.
	if err := os.WriteFile(st.StatePath(), []byte(`{"schema_version":1,"accounts":{"101":`), 0o644); err != nil {
		t.Fatalf("corrupt state.json: %v", err)
	}

	// LoadState must recover state1 (preserving CircuitBrokenByPlugin=true) from state.json.bak.
	recovered, err := st.LoadState()
	if err != nil {
		t.Fatalf("LoadState should recover from state.json.bak, got error: %v", err)
	}
	acc101, ok := recovered.Accounts["101"]
	if !ok || !acc101.CircuitBrokenByPlugin || acc101.CircuitBreakReason != "severe_ttft_avg_circuit_break" {
		t.Fatalf("expected recovered CircuitBrokenByPlugin=true from state.json.bak, got %+v", acc101)
	}

	// Verify Service.evaluatePool also recovers from backup and emits a clear warning log.
	var logBuf bytes.Buffer
	svc, repo, _, _, cfgStore := newTestServiceHarness(t)
	svc.store = st
	svc.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	svc.nowFunc = func() time.Time { return now }
	cfg := cfgStore.Get()
	sc := cfg.EffectiveScoring()
	sc.AlgorithmVersion = telemetry.AlgorithmVersionV2
	cfg.Scoring = &sc
	_ = cfgStore.Save(cfg)
	repo.accounts = []telemetry.AccountRuntimeRow{
		{ID: 101, Name: "cb-acc", Platform: "anthropic", Status: "active", Priority: 600, Schedulable: false},
	}

	ov, err := svc.GetOverview(context.Background(), OverviewFilter{IncludeDisabled: true, Refresh: true})
	if err != nil {
		t.Fatalf("GetOverview with corrupt state.json: %v", err)
	}
	if len(ov.Accounts) != 1 || !ov.Accounts[0].CircuitBrokenByPlugin {
		t.Fatalf("expected Service to preserve CircuitBrokenByPlugin=true via state.json.bak, got %+v", ov.Accounts)
	}
	if !strings.Contains(logBuf.String(), "state.json.bak") {
		t.Fatalf("expected warning log mentioning state.json.bak recovery, got: %s", logBuf.String())
	}

	// Saving while state.json is corrupt must NOT overwrite state.json.bak with corrupt bytes.
	if err := st.SaveState(state2); err != nil {
		t.Fatalf("SaveState heal: %v", err)
	}
	bakRaw, err := os.ReadFile(st.StateBackupPath())
	if err != nil {
		t.Fatalf("read state.json.bak: %v", err)
	}
	if _, err := parseScoringState(bakRaw); err != nil {
		t.Fatalf("state.json.bak was corrupted by SaveState over corrupt state.json: %v", err)
	}

	// If BOTH state.json and state.json.bak are corrupt, LoadState returns an error so caller can fall back.
	_ = os.WriteFile(st.StatePath(), []byte(`{corrupt`), 0o644)
	_ = os.WriteFile(st.StateBackupPath(), []byte(`{also-corrupt`), 0o644)
	if _, err := st.LoadState(); err == nil {
		t.Fatal("expected error when both state.json and state.json.bak are corrupt")
	}
}

// -----------------------------------------------------------------------------
// 3. GetOverview singleflight caller-cancel isolation
// -----------------------------------------------------------------------------

type gatedAccountsRepo struct {
	*mockFeatureRepo
	started chan struct{}
	release chan struct{}
	ctxErr  atomic.Value
}

func (g *gatedAccountsRepo) QueryAllActiveAccounts(ctx context.Context) ([]telemetry.AccountRuntimeRow, error) {
	select {
	case <-g.started:
	default:
		close(g.started)
	}
	select {
	case <-ctx.Done():
		g.ctxErr.Store(ctx.Err())
		return nil, ctx.Err()
	case <-g.release:
	}
	if err := ctx.Err(); err != nil {
		g.ctxErr.Store(err)
		return nil, err
	}
	return g.mockFeatureRepo.QueryAllActiveAccounts(ctx)
}

func TestService_GetOverview_SingleflightCallerCancelIsolation(t *testing.T) {
	svc, baseRepo, _, _, _ := newTestServiceHarness(t)
	gated := &gatedAccountsRepo{
		mockFeatureRepo: baseRepo,
		started:         make(chan struct{}),
		release:         make(chan struct{}),
	}
	svc.repo = gated

	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()

	var (
		errA, errB   error
		respB        *ScoringOverviewResponse
		doneA        = make(chan struct{})
		doneB        = make(chan struct{})
	)

	// Caller A starts the singleflight query.
	go func() {
		defer close(doneA)
		_, errA = svc.GetOverview(ctxA, OverviewFilter{})
	}()

	// Wait until QueryAllActiveAccounts is actually in flight.
	select {
	case <-gated.started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for singleflight leader to start")
	}

	// Caller B joins the same singleflight key.
	go func() {
		defer close(doneB)
		respB, errB = svc.GetOverview(context.Background(), OverviewFilter{})
	}()
	// Give Caller B a brief moment to register on sfGroup.DoChan("full").
	time.Sleep(30 * time.Millisecond)

	// Cancel Caller A -> Caller A must return context.Canceled promptly WITHOUT cancelling the shared query!
	cancelA()
	select {
	case <-doneA:
	case <-time.After(2 * time.Second):
		t.Fatal("cancelling caller A did not return promptly")
	}
	if !errors.Is(errA, context.Canceled) {
		t.Fatalf("expected caller A to receive context.Canceled, got %v", errA)
	}

	// Unblock the shared DB query -> Caller B MUST succeed and only 1 DB call should have executed.
	close(gated.release)
	select {
	case <-doneB:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for coalesced caller B")
	}
	if errB != nil {
		t.Fatalf("coalesced caller B was poisoned by caller A cancellation: %v", errB)
	}
	if respB == nil || len(respB.Accounts) == 0 {
		t.Fatalf("expected valid overview response for caller B, got %+v", respB)
	}
	if v := gated.ctxErr.Load(); v != nil {
		t.Fatalf("detached singleflight context should not have been cancelled, got %v", v)
	}
	baseRepo.mu.Lock()
	calls := baseRepo.activeQueryCalls
	baseRepo.mu.Unlock()
	if calls != 1 {
		t.Fatalf("expected 1 coalesced DB query, got %d", calls)
	}
}

// -----------------------------------------------------------------------------
// 4. ListDailyDates (mtime, size) cache & audit compaction efficiency
// -----------------------------------------------------------------------------

func TestStore_ListDailyDates_MtimeSizeCache(t *testing.T) {
	dir := t.TempDir()
	writer, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore writer: %v", err)
	}

	score1 := 91.5
	score2 := 82.0
	score3 := 77.5
	for _, item := range []struct {
		date  string
		score float64
		accs  int
	}{
		{"2026-12-08", score1, 2},
		{"2026-12-09", score2, 3},
		{"2026-12-10", score3, 4},
	} {
		s := item.score
		accs := make([]DailyAccountReport, item.accs)
		if err := writer.SaveDailyReport(&DailyReport{
			Date:        item.date,
			Timezone:    "Asia/Shanghai",
			GeneratedAt: "2026-12-10T01:00:00Z",
			IsFinalized: true,
			PoolSummary: DailyPoolSummary{AvgDailyScore: &s},
			Accounts:    accs,
		}, 0); err != nil {
			t.Fatalf("SaveDailyReport %s: %v", item.date, err)
		}
	}

	// Open a fresh Store (cold cache) over the same directory.
	st, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore reader: %v", err)
	}

	// Call 1: cold cache reads all 3 files.
	dates1, err := st.ListDailyDates()
	if err != nil {
		t.Fatalf("ListDailyDates 1: %v", err)
	}
	if len(dates1) != 3 || st.dailyCacheReads != 3 {
		t.Fatalf("expected 3 dates and 3 cold disk reads, got len=%d reads=%d", len(dates1), st.dailyCacheReads)
	}

	// Mutating returned pointer must NOT corrupt cache.
	*dates1[0].AvgDailyScore = 0.0

	// Call 2: warm cache performs ZERO disk reads and preserves original AvgDailyScore.
	dates2, err := st.ListDailyDates()
	if err != nil {
		t.Fatalf("ListDailyDates 2: %v", err)
	}
	if st.dailyCacheReads != 3 {
		t.Fatalf("expected 0 additional disk reads on cached ListDailyDates, got total reads=%d", st.dailyCacheReads)
	}
	if dates2[0].AvgDailyScore == nil || *dates2[0].AvgDailyScore != score3 {
		t.Fatalf("expected uncorrupted cached AvgDailyScore=%.1f, got %v", score3, dates2[0].AvgDailyScore)
	}

	// Externally modify 2026-12-09.json on disk (different size & future mtime) -> only 1 file re-read!
	modPath, _ := st.DailyPath("2026-12-09")
	newScore := 99.25
	modRep := DailyReport{
		SchemaVersion: dailyReportSchemaVersion,
		Date:          "2026-12-09",
		Timezone:      "UTC",
		GeneratedAt:   "2026-12-10T05:00:00Z",
		IsFinalized:   true,
		PoolSummary:   DailyPoolSummary{AvgDailyScore: &newScore},
		Accounts:      make([]DailyAccountReport, 7),
	}
	modBytes, _ := json.MarshalIndent(modRep, "", "  ")
	if err := os.WriteFile(modPath, append(modBytes, '\n'), 0o644); err != nil {
		t.Fatalf("overwrite 2026-12-09: %v", err)
	}
	future := time.Now().Add(5 * time.Second)
	_ = os.Chtimes(modPath, future, future)

	dates3, err := st.ListDailyDates()
	if err != nil {
		t.Fatalf("ListDailyDates 3: %v", err)
	}
	if st.dailyCacheReads != 4 {
		t.Fatalf("expected exactly 1 incremental disk read after modifying 1 file, got total reads=%d", st.dailyCacheReads)
	}
	if dates3[1].Date != "2026-12-09" || dates3[1].AccountCount != 7 || dates3[1].Timezone != "UTC" || *dates3[1].AvgDailyScore != 99.25 {
		t.Fatalf("expected refreshed summary for 2026-12-09, got %+v", dates3[1])
	}

	// Delete 2026-12-08.json on disk -> evicted from cache with 0 disk reads.
	delPath, _ := st.DailyPath("2026-12-08")
	if err := os.Remove(delPath); err != nil {
		t.Fatal(err)
	}
	dates4, err := st.ListDailyDates()
	if err != nil {
		t.Fatalf("ListDailyDates 4: %v", err)
	}
	if len(dates4) != 2 || st.dailyCacheReads != 4 {
		t.Fatalf("expected 2 dates and 0 extra reads after deletion, got len=%d reads=%d", len(dates4), st.dailyCacheReads)
	}
	if _, stillCached := st.dailyDateCache["2026-12-08"]; stillCached {
		t.Fatalf("expected deleted date 2026-12-08 to be evicted from cache")
	}
}

func TestStore_AuditCompaction_NoRedundantFullFileScans(t *testing.T) {
	// Case A: File exceeds legacy 64 bytes/line threshold (500*64 = 32 KB) while far below
	// maxAuditLines=500 and maxAuditBytes=5MiB -> MUST trigger ZERO full-file scans!
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	st.maxAuditLines = 500
	st.keepAuditLines = 250
	st.maxAuditBytes = 5 * 1024 * 1024

	largeReason := strings.Repeat("x", 4096)
	for i := 1; i <= 40; i++ {
		if err := st.AppendAudit(PriorityAuditRecord{
			RunID:      fmt.Sprintf("large-%03d", i),
			ExecutedAt: time.Now().UTC().Format(time.RFC3339),
			Trigger:    "auto",
			DryRun:     true,
			Reason:     largeReason,
		}); err != nil {
			t.Fatalf("AppendAudit %d: %v", i, err)
		}
	}
	info, err := os.Stat(st.AuditPath())
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() <= int64(st.maxAuditLines)*64 {
		t.Fatalf("test setup error: expected file size > %d, got %d", int64(st.maxAuditLines)*64, info.Size())
	}
	if st.auditCompactScans != 0 {
		t.Fatalf("expected 0 full-file compaction scans while below line/byte caps, got %d", st.auditCompactScans)
	}

	// Case B: Line-based compaction only scans when exceeding maxAuditLines.
	st2, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore st2: %v", err)
	}
	st2.maxAuditLines = 15
	st2.keepAuditLines = 8
	st2.maxAuditBytes = 1024 * 1024

	for i := 1; i <= 30; i++ {
		if err := st2.AppendAudit(PriorityAuditRecord{
			RunID:      fmt.Sprintf("run-%03d", i),
			ExecutedAt: time.Now().UTC().Format(time.RFC3339),
			Trigger:    "manual",
			DryRun:     true,
			Reason:     "compact-check",
		}); err != nil {
			t.Fatalf("st2.AppendAudit %d: %v", i, err)
		}
	}
	if st2.auditCompactScans > 3 {
		t.Fatalf("expected at most 3 compaction scans for 30 appends (max=15, keep=8), got %d", st2.auditCompactScans)
	}
	entries, err := st2.ListAudit(50)
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(entries) < 8 || len(entries) > 15 || entries[0].RunID != "run-030" {
		t.Fatalf("unexpected compacted audit entries: len=%d newest=%q", len(entries), entries[0].RunID)
	}
}

// -----------------------------------------------------------------------------
// 5. Tightened isUpstreamAuthError (typed/sentinel only, zero false positives)
// -----------------------------------------------------------------------------

type customHTTPStatusErr struct {
	code int
	msg  string
}

func (e *customHTTPStatusErr) Error() string       { return e.msg }
func (e *customHTTPStatusErr) HTTPStatusCode() int { return e.code }

func TestIsUpstreamAuthError_TypedOnlyAndRejectsFalsePositives(t *testing.T) {
	trueCases := []struct {
		name string
		err  error
	}{
		{"sentinel ErrUpstreamAuthFailed", ErrUpstreamAuthFailed},
		{"wrapped ErrUpstreamAuthFailed", fmt.Errorf("sync aborted: %w", ErrUpstreamAuthFailed)},
		{"UpstreamAuthError 401", &UpstreamAuthError{StatusCode: http.StatusUnauthorized}},
		{"UpstreamAuthError 403", &UpstreamAuthError{StatusCode: http.StatusForbidden}},
		{"UpstreamAuthError 423", &UpstreamAuthError{StatusCode: http.StatusLocked}},
		{"wrapped UpstreamAuthError", fmt.Errorf("admin api: %w", &UpstreamAuthError{StatusCode: http.StatusForbidden})},
		{"typed HTTPStatusCode 401", &customHTTPStatusErr{code: 401, msg: "rejected"}},
		{"typed HTTPStatusCode 403", &customHTTPStatusErr{code: 403, msg: "rejected"}},
		{"typed HTTPStatusCode 423", &customHTTPStatusErr{code: 423, msg: "locked"}},
	}
	for _, tc := range trueCases {
		if !isUpstreamAuthError(tc.err) {
			t.Errorf("%s: expected isUpstreamAuthError=true, got false", tc.name)
		}
	}

	falseCases := []struct {
		name string
		err  error
	}{
		{"nil error", nil},
		{"account id 4010", errors.New("failed to update account 4010 in database")},
		{"duration 403ms", errors.New("postgres query timed out after 403ms")},
		{"row count 423", errors.New("unexpected row 423 scan failure")},
		{"substring unauthorized", errors.New("local config file permission unauthorized")},
		{"substring forbidden", errors.New("forbidden filename pattern in path")},
		{"substring upstream auth", errors.New("note: upstream auth config not set")},
		{"typed HTTPStatusCode 500", &customHTTPStatusErr{code: 500, msg: "internal error"}},
		{"typed HTTPStatusCode 429", &customHTTPStatusErr{code: 429, msg: "rate limited"}},
	}
	for _, tc := range falseCases {
		if isUpstreamAuthError(tc.err) {
			t.Errorf("%s: expected isUpstreamAuthError=false (no substring false positive), got true", tc.name)
		}
	}

	// Verify HTTP handler maps unrelated "401/403/423" string errors to 500 SCHEDULING_APPLY_FAILED,
	// while real UpstreamAuthError maps to 502 UPSTREAM_AUTH_FAILED.
	svc, _, syncClient, _, _ := newTestServiceHarness(t)
	h := NewHandler(svc, &stubEnabledChecker{enabled: true})
	mux := http.NewServeMux()
	h.RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	// False-positive string error -> 500 SCHEDULING_APPLY_FAILED
	syncClient.execErr = errors.New("account 4031 update failed after 401ms (row 423)")
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/apply", bytes.NewBufferString(`{"dry_run":false}`))
	req.Header.Set("x-api-key", "some-key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for non-auth error containing 401/403/423, got %d (%s)", rec.Code, rec.Body.String())
	}
	var env map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env["reason"] != "SCHEDULING_APPLY_FAILED" {
		t.Fatalf("expected reason SCHEDULING_APPLY_FAILED, got %v", env["reason"])
	}

	// Real UpstreamAuthError -> 502 UPSTREAM_AUTH_FAILED
	syncClient.execErr = &UpstreamAuthError{StatusCode: http.StatusUnauthorized}
	req2 := httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/apply", bytes.NewBufferString(`{"dry_run":false}`))
	req2.Header.Set("x-api-key", "bad-key")
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for UpstreamAuthError, got %d (%s)", rec2.Code, rec2.Body.String())
	}
	env = map[string]any{}
	_ = json.Unmarshal(rec2.Body.Bytes(), &env)
	if env["reason"] != "UPSTREAM_AUTH_FAILED" {
		t.Fatalf("expected reason UPSTREAM_AUTH_FAILED, got %v", env["reason"])
	}
}
