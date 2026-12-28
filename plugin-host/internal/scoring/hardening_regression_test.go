package scoring

import (
	"bytes"
	"context"
	"encoding/json"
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

// -----------------------------------------------------------------------------
// 6. Item 38: Composite Rollback, Anti-Overwrite Guardrails, Idempotency & Fault Tolerance
// -----------------------------------------------------------------------------

func TestService_Rollback_CompositeCircuitBreakOrderStateCleanAndDryRunZeroWrite(t *testing.T) {
	type recordedCall struct {
		Method      string
		Path        string
		Priority    *int
		Schedulable *bool
	}
	var callsMu sync.Mutex
	var calls []recordedCall

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		entry := recordedCall{Method: r.Method, Path: r.URL.Path}
		if v, ok := body["priority"].(float64); ok {
			p := int(v)
			entry.Priority = &p
		}
		if v, ok := body["schedulable"].(bool); ok {
			entry.Schedulable = &v
		}
		callsMu.Lock()
		calls = append(calls, entry)
		callsMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	svc, _, _, store, cfgStore := newTestServiceHarness(t)
	svc.syncClient = NewSub2APIAdminClient(upstream.URL, "admin-key-123")
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	svc.nowFunc = func() time.Time { return now }

	// Seed state.json with dirty circuit-break, canary, explore, and dwell fields on account 101 & untouched 999.
	cbAt := now.Add(-15 * time.Minute)
	resumeAt := now.Add(45 * time.Minute)
	canaryAt := now.Add(-5 * time.Minute)
	exploreAt := now.Add(-3 * time.Minute)
	p600 := 600
	p10 := 10
	if err := store.SaveState(ScoringStateFile{
		UpdatedAt:          now.Add(-time.Minute),
		ScoringProfileHash: cfgStore.Get().EffectiveScoring().ScoringProfileHash(),
		Accounts: map[string]AccountScoringState{
			"101": {
				AccountID:                    101,
				EMAScore:                     32.5,
				HasEMA:                       true,
				LastProjectedPriority:        600,
				LastAppliedPriority:          &p600,
				AssignedTier:                 TierQuarantine,
				HealthState:                  HealthStateQuarantined,
				PendingTargetTier:            TierDegraded,
				PendingTargetPrio:            200,
				PendingDwellTicks:            2,
				PendingTTFTCircuitBreakTicks: 3,
				CircuitBrokenByPlugin:        true,
				CircuitBrokenAt:              &cbAt,
				CircuitBreakResumeAt:         &resumeAt,
				CircuitBreakReason:           "severe_ttft_avg_circuit_break",
				CircuitBreakFailCount:        2,
				CanaryStartedAt:              &canaryAt,
				CanaryFromCircuitBreak:       true,
				ExploreStartedAt:             &exploreAt,
				DemotedSince:                 &cbAt,
				LastSeenActiveAt:             &cbAt,
			},
			"102": {
				AccountID:             102,
				EMAScore:              88.0,
				HasEMA:                true,
				LastProjectedPriority: 10,
				LastAppliedPriority:   &p10,
				PendingTargetTier:     TierPrimary,
				PendingTargetPrio:     1,
				PendingDwellTicks:     1,
				LastSeenActiveAt:      &cbAt,
			},
			"999": {
				AccountID:         999,
				EMAScore:          71.5,
				HasEMA:            true,
				PendingTargetTier: TierStandby,
				PendingTargetPrio: 50,
				PendingDwellTicks: 2,
				LastSeenActiveAt:  &cbAt,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Seed a composite target audit record: 101 (priority 1->600 + schedulable true->false), 102 (priority 50->10).
	origTrue := true
	origFalse := false
	targetRunID := "apply-20261220T114500Z-cb01"
	if err := store.AppendAudit(PriorityAuditRecord{
		RunID:      targetRunID,
		ExecutedAt: cbAt.Format(time.RFC3339),
		Trigger:    "auto",
		DryRun:     false,
		Reason:     "scheduled auto-apply",
		Summary:    PriorityAuditSummary{TotalEvaluated: 2, Eligible: 2, Applied: 2},
		Changes: []PriorityApplyChange{
			{
				AccountID: 101, AccountName: "claude-01",
				OldPriority: 1, NewPriority: 600, PriorityDelta: 599,
				OldSchedulable: &origTrue, NewSchedulable: &origFalse, SchedulableChanged: true,
				DynamicScore: 22.0, Status: "applied", Reason: "ttft_circuit_break_disabled", HTTPStatus: 200,
			},
			{
				AccountID: 102, AccountName: "openai-02",
				OldPriority: 50, NewPriority: 10, PriorityDelta: -40,
				DynamicScore: 91.0, Status: "applied", Reason: "score_promoted", HTTPStatus: 200,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. dry_run=true -> 0 upstream writes, exact reverse diff, state.json & audit untouched.
	dryTrue := true
	dryFalse := false
	dryResp, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
		RunID:  targetRunID,
		DryRun: &dryTrue,
	}, ForwardedAuth{AuthType: "bearer", BearerToken: "tok"})
	if err != nil {
		t.Fatalf("dry-run RollbackScheduling failed: %v", err)
	}
	callsMu.Lock()
	dryHits := len(calls)
	callsMu.Unlock()
	if dryHits != 0 {
		t.Fatalf("dry_run rollback must issue 0 upstream calls, got %d", dryHits)
	}
	if !dryResp.DryRun || dryResp.Summary.DryRunPlanned != 2 || len(dryResp.Changes) != 2 {
		t.Fatalf("unexpected dry-run rollback response: %+v", dryResp)
	}
	ch101Dry := dryResp.Changes[0]
	if ch101Dry.OldPriority != 600 || ch101Dry.NewPriority != 1 || ch101Dry.OldSchedulable == nil || *ch101Dry.OldSchedulable != false || ch101Dry.NewSchedulable == nil || *ch101Dry.NewSchedulable != true || !ch101Dry.SchedulableChanged {
		t.Fatalf("unexpected reverse dry-run diff for 101: %+v", ch101Dry)
	}
	stAfterDry, _ := store.LoadState()
	if !stAfterDry.Accounts["101"].CircuitBrokenByPlugin {
		t.Fatalf("dry-run rollback must not modify state.json")
	}

	// 2. dry_run=false -> restores OldPriority FIRST, then OldSchedulable=true SECOND; cleans state.json; appends audit.
	liveResp, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
		RunID:  targetRunID,
		DryRun: &dryFalse,
		Reason: "operator verified healthy",
	}, ForwardedAuth{AuthType: "bearer", BearerToken: "tok"})
	if err != nil {
		t.Fatalf("live RollbackScheduling failed: %v", err)
	}
	if liveResp.DryRun || liveResp.Summary.Applied != 2 || liveResp.RunID == "" {
		t.Fatalf("unexpected live rollback response: %+v", liveResp)
	}

	// Verify exact HTTP call ordering:
	// Call 0: PUT /api/v1/admin/accounts/101 {"priority":1}
	// Call 1: POST /api/v1/admin/accounts/101/schedulable {"schedulable":true}
	// Call 2: PUT /api/v1/admin/accounts/102 {"priority":50}
	callsMu.Lock()
	gotCalls := append([]recordedCall(nil), calls...)
	callsMu.Unlock()
	if len(gotCalls) != 3 {
		t.Fatalf("expected exactly 3 upstream calls (PUT 101 -> POST 101/schedulable -> PUT 102), got %d: %+v", len(gotCalls), gotCalls)
	}
	if gotCalls[0].Method != http.MethodPut || gotCalls[0].Path != "/api/v1/admin/accounts/101" || gotCalls[0].Priority == nil || *gotCalls[0].Priority != 1 {
		t.Fatalf("call[0] must restore priority=1 FIRST, got %+v", gotCalls[0])
	}
	if gotCalls[1].Method != http.MethodPost || gotCalls[1].Path != "/api/v1/admin/accounts/101/schedulable" || gotCalls[1].Schedulable == nil || *gotCalls[1].Schedulable != true {
		t.Fatalf("call[1] must restore schedulable=true SECOND, got %+v", gotCalls[1])
	}
	if gotCalls[2].Method != http.MethodPut || gotCalls[2].Path != "/api/v1/admin/accounts/102" || gotCalls[2].Priority == nil || *gotCalls[2].Priority != 50 {
		t.Fatalf("call[2] must restore 102 priority=50 only, got %+v", gotCalls[2])
	}

	// Verify state.json cleaned for 101 & 102 while 999 remains untouched.
	stAfterLive, err := store.LoadState()
	if err != nil {
		t.Fatalf("LoadState after live rollback: %v", err)
	}
	s101 := stAfterLive.Accounts["101"]
	if s101.CircuitBrokenByPlugin || s101.CircuitBrokenAt != nil || s101.CircuitBreakResumeAt != nil || s101.CircuitBreakReason != "" {
		t.Fatalf("expected circuit-break fields cleared on 101, got %+v", s101)
	}
	if s101.CanaryStartedAt != nil || s101.ExploreStartedAt != nil || s101.PendingDwellTicks != 0 || s101.PendingTargetTier != "" || s101.PendingTargetPrio != 0 || s101.PendingTTFTCircuitBreakTicks != 0 {
		t.Fatalf("expected canary/explore/dwell fields cleared on 101, got %+v", s101)
	}
	if s101.LastAppliedPriority == nil || *s101.LastAppliedPriority != 1 || s101.LastPriorityChangeAt == nil || !s101.LastPriorityChangeAt.Equal(now) {
		t.Fatalf("expected LastAppliedPriority=1 & LastPriorityChangeAt=%v on 101, got %+v", now, s101)
	}
	s999 := stAfterLive.Accounts["999"]
	if s999.PendingDwellTicks != 2 || s999.PendingTargetTier != TierStandby || s999.EMAScore != 71.5 {
		t.Fatalf("unrelated account 999 state must remain untouched, got %+v", s999)
	}

	// Verify new audit record & bidirectional link on target record.
	audits, err := store.ListAudit(10)
	if err != nil || len(audits) != 2 {
		t.Fatalf("expected 2 audit records, got %d err=%v", len(audits), err)
	}
	if audits[0].Trigger != "rollback" || audits[0].RollbackOfRunID != targetRunID || audits[0].RunID != liveResp.RunID {
		t.Fatalf("unexpected rollback audit record: %+v", audits[0])
	}
	if audits[1].RunID != targetRunID || audits[1].RolledBackByRunID != liveResp.RunID || audits[1].RollbackStatus != "full" {
		t.Fatalf("expected target audit record linked to rollback %q (full), got %+v", liveResp.RunID, audits[1])
	}
}

func TestService_Rollback_PauseAutoModePrevents60sOverwriteAndPinPersists(t *testing.T) {
	var upstreamWrites atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamWrites.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	svc, _, _, store, cfgStore := newTestServiceHarness(t)
	svc.syncClient = NewSub2APIAdminClient(upstream.URL, "admin-key-auto")
	now := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	svc.nowFunc = func() time.Time { return now }

	// Start in auto mode so scheduler ticks WOULD write upstream if not paused.
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.Scheduling.Mode = "auto"
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if !svc.AutoApplyReady() {
		t.Fatal("expected AutoApplyReady=true in auto mode with admin key")
	}

	if err := store.AppendAudit(PriorityAuditRecord{
		RunID:      "apply-auto-overwrite-guard",
		ExecutedAt: now.Add(-time.Minute).Format(time.RFC3339),
		Trigger:    "auto",
		DryRun:     false,
		Changes: []PriorityApplyChange{
			{AccountID: 101, AccountName: "claude-01", OldPriority: 50, NewPriority: 1, PriorityDelta: -49, Status: "applied", HTTPStatus: 200},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Omit PauseAutoMode (nil -> defaults to true!) and set PinRolledBack=true.
	liveFalse := false
	resp, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
		RunID:         "apply-auto-overwrite-guard",
		DryRun:        &liveFalse,
		PinRolledBack: true,
	}, ForwardedAuth{AuthType: "bearer", BearerToken: "tok"})
	if err != nil {
		t.Fatalf("RollbackScheduling failed: %v", err)
	}
	if !resp.PausedAutoMode || resp.SchedulingModeBefore != "auto" || resp.SchedulingModeAfter != "dry_run" {
		t.Fatalf("expected auto mode paused -> dry_run, got %+v", resp)
	}
	if len(resp.NewlyPinnedAccountIDs) != 1 || resp.NewlyPinnedAccountIDs[0] != 101 {
		t.Fatalf("expected account 101 newly pinned, got %+v", resp.NewlyPinnedAccountIDs)
	}
	if svc.AutoApplyReady() {
		t.Fatal("expected AutoApplyReady=false immediately after rollback paused auto mode")
	}

	// Reload config from disk to verify persistence of BOTH mode=dry_run and PinnedAccountIDs=[101].
	if err := cfgStore.Reload(); err != nil {
		t.Fatal(err)
	}
	reloadedSc := cfgStore.Get().EffectiveScoring()
	if reloadedSc.Scheduling.Mode != "dry_run" {
		t.Fatalf("expected persisted mode=dry_run, got %q", reloadedSc.Scheduling.Mode)
	}
	if len(reloadedSc.Scheduling.PinnedAccountIDs) != 1 || reloadedSc.Scheduling.PinnedAccountIDs[0] != 101 {
		t.Fatalf("expected persisted pinned_account_ids=[101], got %v", reloadedSc.Scheduling.PinnedAccountIDs)
	}

	// Simulate 3 subsequent scheduled ticks (60s, 120s, 180s later): MUST issue ZERO upstream writes!
	writesAfterRollback := upstreamWrites.Load()
	for tick := 1; tick <= 3; tick++ {
		svc.nowFunc = func() time.Time { return now.Add(time.Duration(tick) * time.Minute) }
		if err := svc.RunScheduledTick(context.Background()); err != nil {
			t.Fatalf("RunScheduledTick #%d failed: %v", tick, err)
		}
	}
	if upstreamWrites.Load() != writesAfterRollback {
		t.Fatalf("expected 0 upstream writes across 3 subsequent ticks after rollback paused auto mode, got %d extra writes",
			upstreamWrites.Load()-writesAfterRollback)
	}
}

func TestService_Rollback_IdempotencyPartialSubsetAndFaultTolerance(t *testing.T) {
	t.Run("partial subset A then remaining B then 409 conflict", func(t *testing.T) {
		var hits atomic.Int64
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		svc, _, _, store, _ := newTestServiceHarness(t)
		svc.syncClient = NewSub2APIAdminClient(upstream.URL, "k")

		runID := "apply-subset-1"
		if err := store.AppendAudit(PriorityAuditRecord{
			RunID:  runID,
			DryRun: false,
			Changes: []PriorityApplyChange{
				{AccountID: 101, AccountName: "A", OldPriority: 50, NewPriority: 10, Status: "applied", HTTPStatus: 200},
				{AccountID: 102, AccountName: "B", OldPriority: 20, NewPriority: 200, Status: "applied", HTTPStatus: 200},
			},
		}); err != nil {
			t.Fatal(err)
		}

		// 1. Roll back subset [101] -> succeeds (1 HTTP call)
		liveFalse := false
		dryTrue := true
		r1, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
			RunID: runID, AccountIDs: []int64{101}, DryRun: &liveFalse,
		}, ForwardedAuth{AuthType: "bearer", BearerToken: "t"})
		if err != nil || r1.Summary.Applied != 1 || hits.Load() != 1 {
			t.Fatalf("subset [101] rollback failed: resp=%+v err=%v hits=%d", r1, err, hits.Load())
		}

		// 2. Explicit [101, 102] with dry_run=true -> 200 preview skips [101], plans [102] (0 HTTP calls)
		pvMix, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
			RunID: runID, AccountIDs: []int64{101, 102}, DryRun: &dryTrue,
		}, ForwardedAuth{AuthType: "bearer", BearerToken: "t"})
		if err != nil || pvMix.Summary.DryRunPlanned != 1 || pvMix.Summary.Skipped != 1 || hits.Load() != 1 {
			t.Fatalf("explicit mixed [101,102] preview failed: resp=%+v err=%v hits=%d", pvMix, err, hits.Load())
		}

		// 3. Explicit [101, 102] with dry_run=false -> unified P2-1 contract: skips [101], applies ONLY [102] (1 HTTP call)!
		r2, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
			RunID: runID, AccountIDs: []int64{101, 102}, DryRun: &liveFalse,
		}, ForwardedAuth{AuthType: "bearer", BearerToken: "t"})
		if err != nil || r2.Summary.Applied != 1 || r2.Summary.Skipped != 1 || hits.Load() != 2 {
			t.Fatalf("explicit mixed [101,102] live rollback failed: resp=%+v err=%v hits=%d", r2, err, hits.Load())
		}
		if len(r2.SkippedAlreadyRolledBack) != 1 || r2.SkippedAlreadyRolledBack[0] != 101 {
			t.Fatalf("expected skipped_already_rolled_back=[101], got %+v", r2.SkippedAlreadyRolledBack)
		}

		// 4. Repeat explicit [101, 102] and full-batch rollback after all accounts restored -> 409 Conflict, 0 additional HTTP calls
		_, err = svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
			RunID: runID, AccountIDs: []int64{101, 102}, DryRun: &liveFalse,
		}, ForwardedAuth{AuthType: "bearer", BearerToken: "t"})
		var conflictErr *RollbackConflictError
		if !errors.As(err, &conflictErr) || len(conflictErr.ConflictingIDs) != 2 {
			t.Fatalf("expected 409 RollbackConflictError for [101,102], got %v", err)
		}
		_, err = svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
			RunID: runID, DryRun: &liveFalse,
		}, ForwardedAuth{AuthType: "bearer", BearerToken: "t"})
		if !errors.Is(err, ErrRollbackConflict) {
			t.Fatalf("expected ErrRollbackConflict after full rollback, got %v", err)
		}
		if hits.Load() != 2 {
			t.Fatalf("duplicate rollbacks must issue 0 upstream calls, got %d total", hits.Load())
		}
	})

	t.Run("single account 404 continues remaining accounts", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/101") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		svc, _, _, store, _ := newTestServiceHarness(t)
		svc.syncClient = NewSub2APIAdminClient(upstream.URL, "k")

		runID := "apply-404-tolerant"
		if err := store.AppendAudit(PriorityAuditRecord{
			RunID:  runID,
			DryRun: false,
			Changes: []PriorityApplyChange{
				{AccountID: 101, AccountName: "deleted-acc", OldPriority: 50, NewPriority: 10, Status: "applied", HTTPStatus: 200},
				{AccountID: 102, AccountName: "live-acc", OldPriority: 20, NewPriority: 200, Status: "applied", HTTPStatus: 200},
			},
		}); err != nil {
			t.Fatal(err)
		}

		liveFalse := false
		resp, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
			RunID: runID, DryRun: &liveFalse,
		}, ForwardedAuth{AuthType: "bearer", BearerToken: "t"})
		if err != nil {
			t.Fatalf("404 on single account should not return fatal batch error, got %v", err)
		}
		if resp.Summary.Failed != 1 || resp.Summary.Applied != 1 {
			t.Fatalf("expected 1 failed (404) + 1 applied, got %+v", resp.Summary)
		}
		if resp.Changes[0].Status != "failed" || resp.Changes[0].HTTPStatus != http.StatusNotFound {
			t.Fatalf("expected account 101 failed/404, got %+v", resp.Changes[0])
		}
		if resp.Changes[1].Status != "applied" || resp.Changes[1].HTTPStatus != http.StatusOK {
			t.Fatalf("expected account 102 applied/200 despite 101 404, got %+v", resp.Changes[1])
		}
	})

	for _, fatalCode := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusLocked} {
		t.Run(fmt.Sprintf("fast abort on upstream %d", fatalCode), func(t *testing.T) {
			var hits atomic.Int64
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(fatalCode)
			}))
			defer upstream.Close()

			svc, _, _, store, _ := newTestServiceHarness(t)
			// Keep default concurrency=4 on Sub2APIAdminClient to prove sequential rollback
			// strictly guarantees zero calls to subsequent accounts after 401/403/423!
			svc.syncClient = NewSub2APIAdminClient(upstream.URL, "k")

			runID := fmt.Sprintf("apply-abort-%d", fatalCode)
			if err := store.AppendAudit(PriorityAuditRecord{
				RunID:  runID,
				DryRun: false,
				Changes: []PriorityApplyChange{
					{AccountID: 101, AccountName: "A", OldPriority: 50, NewPriority: 10, Status: "applied", HTTPStatus: 200},
					{AccountID: 102, AccountName: "B", OldPriority: 60, NewPriority: 20, Status: "applied", HTTPStatus: 200},
					{AccountID: 103, AccountName: "C", OldPriority: 70, NewPriority: 30, Status: "applied", HTTPStatus: 200},
				},
			}); err != nil {
				t.Fatal(err)
			}

			liveFalse := false
			resp, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
				RunID: runID, DryRun: &liveFalse,
			}, ForwardedAuth{AuthType: "bearer", BearerToken: "t"})
			if !errors.Is(err, ErrUpstreamAuthFailed) {
				t.Fatalf("status %d: expected ErrUpstreamAuthFailed, got %v", fatalCode, err)
			}
			if hits.Load() != 1 {
				t.Fatalf("status %d: expected immediate abort after 1 HTTP call, got %d calls", fatalCode, hits.Load())
			}
			if resp == nil || !resp.Aborted || resp.Summary.Failed != 3 {
				t.Fatalf("status %d: expected aborted response with 3 failed changes, got %+v", fatalCode, resp)
			}
			if resp.Changes[0].HTTPStatus != fatalCode {
				t.Fatalf("changes[0] expected HTTPStatus=%d, got %+v", fatalCode, resp.Changes[0])
			}
			for i := 1; i < 3; i++ {
				if resp.Changes[i].Status != "failed" || !strings.Contains(resp.Changes[i].Reason, "aborted_upstream_auth") {
					t.Fatalf("changes[%d] expected aborted_upstream_auth, got %+v", i, resp.Changes[i])
				}
			}
		})
	}
}

// -----------------------------------------------------------------------------
// 7. Item 38 Hidden Bug Regression: Partial Manual Apply Must Not Clobber Unselected Dwell/EMA
// -----------------------------------------------------------------------------

func TestService_ManualPartialApply_PreservesUnselectedAccountDwellAndEMA(t *testing.T) {
	svc, repo, _, store, cfgStore := newTestServiceHarness(t)
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	svc.nowFunc = func() time.Time { return now }

	cfg := cfgStore.Get()
	sc := cfg.EffectiveScoring()
	sc.AlgorithmVersion = telemetry.AlgorithmVersionV2
	cfg.Scoring = &sc
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatal(err)
	}

	p50 := 400
	p95 := 900
	lat := int64(500)
	testedAt := now.Add(-5 * time.Minute)
	// Account 101 (A): selected for manual apply (priority 50 -> T1 Primary 1).
	// Account 102 (B): unselected, mid-dwell confirmation (PendingDwellTicks=2, PendingTargetTier=TierStandby, EMAScore=77.77).
	repo.accounts = []telemetry.AccountRuntimeRow{
		{ID: 101, Name: "acc-A", Platform: "anthropic", Status: "active", Priority: 50, Schedulable: true},
		{ID: 102, Name: "acc-B", Platform: "anthropic", Status: "active", Priority: 200, Schedulable: true},
	}
	repo.usageMulti = map[int64]MultiWindowUsageRow{
		101: {
			AccountID: 101,
			Short:     WindowUsageStats{SuccessCount: 30, TTFTSampleCount: 30, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
			Medium:    WindowUsageStats{SuccessCount: 120, TTFTSampleCount: 120, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
			Long:      WindowUsageStats{SuccessCount: 400, TTFTSampleCount: 400, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
		},
		102: {
			AccountID: 102,
			Short:     WindowUsageStats{SuccessCount: 25, TTFTSampleCount: 25, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
			Medium:    WindowUsageStats{SuccessCount: 100, TTFTSampleCount: 100, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
			Long:      WindowUsageStats{SuccessCount: 300, TTFTSampleCount: 300, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
		},
	}
	repo.errorsMulti = map[int64]MultiWindowErrorRow{}
	repo.schedTests = map[int64]ScheduledTestAggRow{
		101: {AccountID: 101, LatestLatencyMs: &lat, LatestStatus: "success", LatestCreatedAt: &testedAt, WindowTotalCount: 5, WindowSuccessCount: 5, AvgLatencyMs: &lat, P50LatencyMs: &lat, P95LatencyMs: &lat},
		102: {AccountID: 102, LatestLatencyMs: &lat, LatestStatus: "success", LatestCreatedAt: &testedAt, WindowTotalCount: 5, WindowSuccessCount: 5, AvgLatencyMs: &lat, P50LatencyMs: &lat, P95LatencyMs: &lat},
	}

	prevEval := now.Add(-1 * time.Minute)
	if err := store.SaveState(ScoringStateFile{
		UpdatedAt:          prevEval,
		ScoringProfileHash: sc.ScoringProfileHash(),
		Accounts: map[string]AccountScoringState{
			"101": {
				AccountID:             101,
				EMAScore:              90.0,
				HasEMA:                true,
				LastRawScore:          90.0,
				LastEvaluatedAt:       &prevEval,
				LastProjectedPriority: 50,
				PendingTargetTier:     TierPrimary,
				PendingTargetPrio:     1,
				PendingDwellTicks:     1,
				LastSeenActiveAt:      &prevEval,
			},
			"102": {
				AccountID:             102,
				EMAScore:              77.77,
				HasEMA:                true,
				LastRawScore:          77.77,
				LastEvaluatedAt:       &prevEval,
				LastProjectedPriority: 200,
				AssignedTier:          TierDegraded,
				PendingTargetTier:     TierStandby,
				PendingTargetPrio:     50,
				PendingDwellTicks:     2,
				LastSeenActiveAt:      &prevEval,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Perform partial manual live apply ONLY for Account A (101).
	live := false
	rec, err := svc.ApplyScheduling(
		context.Background(),
		PriorityApplyRequest{
			DryRun:              &live,
			AccountIDs:          []int64{101},
			ForceIgnoreCooldown: true,
			Reason:              "partial manual apply A only",
		},
		ForwardedAuth{AuthType: "bearer", BearerToken: "admin-jwt"},
		"manual",
	)
	if err != nil {
		t.Fatalf("partial ApplyScheduling failed: %v", err)
	}
	if rec.Summary.Applied != 1 || len(rec.Changes) != 1 || rec.Changes[0].AccountID != 101 {
		t.Fatalf("expected only account 101 applied, got %+v", rec)
	}

	// Reload state.json from disk and verify Account B (102) was NOT clobbered!
	persisted, err := store.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	stA := persisted.Accounts["101"]
	if stA.LastAppliedPriority == nil || *stA.LastAppliedPriority == 50 {
		t.Fatalf("expected selected account A (101) priority updated, got %+v", stA)
	}
	if stA.PendingDwellTicks != 0 {
		t.Fatalf("expected selected applied account A (101) dwell cleared to 0, got %d", stA.PendingDwellTicks)
	}

	stB := persisted.Accounts["102"]
	if stB.PendingDwellTicks != 2 {
		t.Fatalf("regression: unselected account B (102) PendingDwellTicks clobbered! want 2, got %d", stB.PendingDwellTicks)
	}
	if stB.PendingTargetTier != TierStandby || stB.PendingTargetPrio != 50 {
		t.Fatalf("regression: unselected account B (102) PendingTargetTier/Prio clobbered! got tier=%q prio=%d", stB.PendingTargetTier, stB.PendingTargetPrio)
	}
	if stB.EMAScore != 77.77 || stB.LastRawScore != 77.77 || !stB.HasEMA {
		t.Fatalf("regression: unselected account B (102) EMA clobbered! want 77.77, got ema=%.2f raw=%.2f", stB.EMAScore, stB.LastRawScore)
	}
}

// -----------------------------------------------------------------------------
// 8. QA P1-1, P1-2, P1-3 Regressions: TOCTOU Auto-Apply Gate, Recursive Rollback Ban, Fail-Closed DryRun
// -----------------------------------------------------------------------------

func TestService_Rollback_TOCTOUConcurrentAutoApplySkippedUnderApplyMu(t *testing.T) {
	rbInFlight := make(chan struct{})
	releaseRb := make(chan struct{})
	var rbSignaled atomic.Bool
	var upstreamHits atomic.Int64

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		if rbSignaled.CompareAndSwap(false, true) {
			close(rbInFlight)
			<-releaseRb
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	svc, _, _, store, cfgStore := newTestServiceHarness(t)
	svc.syncClient = NewSub2APIAdminClient(upstream.URL, "admin-key-toctou")
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	svc.nowFunc = func() time.Time { return now }

	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.Scheduling.Mode = "auto"
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatal(err)
	}

	if err := store.AppendAudit(PriorityAuditRecord{
		RunID:      "apply-toctou-target",
		ExecutedAt: now.Add(-time.Minute).Format(time.RFC3339),
		Trigger:    "auto",
		DryRun:     false,
		Changes: []PriorityApplyChange{
			{AccountID: 101, AccountName: "claude-01", OldPriority: 50, NewPriority: 1, Status: "applied", HTTPStatus: 200},
		},
	}); err != nil {
		t.Fatal(err)
	}

	liveFalse := false
	rbDone := make(chan error, 1)
	go func() {
		_, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
			RunID:  "apply-toctou-target",
			DryRun: &liveFalse,
		}, ForwardedAuth{AuthType: "bearer", BearerToken: "tok"})
		rbDone <- err
	}()

	// Wait until RollbackScheduling holds applyMu and is mid-upstream call (mode is STILL "auto"!).
	select {
	case <-rbInFlight:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for rollback to enter upstream call under applyMu")
	}

	// Simulate RunScheduledTick passing AutoApplyReady()==true BEFORE rollback flips mode to dry_run,
	// then blocking on ApplyScheduling's applyMu.Lock().
	if !svc.AutoApplyReady() {
		t.Fatal("expected AutoApplyReady=true while rollback is still in flight")
	}
	tickDone := make(chan error, 1)
	go func() {
		tickDone <- svc.RunScheduledTick(context.Background())
	}()
	time.Sleep(40 * time.Millisecond)

	// Release rollback -> rollback flips mode="dry_run" and releases applyMu.
	close(releaseRb)

	if err := <-rbDone; err != nil {
		t.Fatalf("RollbackScheduling failed: %v", err)
	}
	if err := <-tickDone; err != nil {
		t.Fatalf("queued RunScheduledTick failed: %v", err)
	}

	// Exactly 1 upstream write (the rollback itself) and ZERO queued auto-apply writes!
	if got := upstreamHits.Load(); got != 1 {
		t.Fatalf("TOCTOU regression: queued auto-apply wrote upstream after rollback paused auto mode! want 1 hit, got %d", got)
	}
	audits, err := store.ListAudit(10)
	if err != nil {
		t.Fatal(err)
	}
	// Only 2 records should exist: the initial target + the rollback record (NO spurious auto record!).
	if len(audits) != 2 || audits[0].Trigger != "rollback" {
		t.Fatalf("expected only target + rollback audit records (no queued auto apply), got %+v", audits)
	}
}

func TestService_Rollback_RejectsRecursiveRollbackAndDefaultsDryRunTrue(t *testing.T) {
	var upstreamHits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	svc, _, _, store, cfgStore := newTestServiceHarness(t)
	svc.syncClient = NewSub2APIAdminClient(upstream.URL, "admin-key-p123")
	cfg := cfgStore.Get()
	cfg.Scoring.Scheduling.Mode = "auto"
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatal(err)
	}

	if err := store.AppendAudit(PriorityAuditRecord{
		RunID:      "apply-orig-p123",
		ExecutedAt: "2026-12-22T10:00:00Z",
		Trigger:    "auto",
		DryRun:     false,
		Changes: []PriorityApplyChange{
			{AccountID: 101, AccountName: "claude-01", OldPriority: 50, NewPriority: 10, Status: "applied", HTTPStatus: 200},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. P1-3: Omitted DryRun (nil) defaults to dry_run=true (fail-closed) -> 0 upstream writes, 0 config/audit mutation!
	previewResp, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
		RunID: "apply-orig-p123",
	}, ForwardedAuth{})
	if err != nil {
		t.Fatalf("omitted dry_run should default to safe preview without error, got %v", err)
	}
	if !previewResp.DryRun || previewResp.Summary.DryRunPlanned != 1 || upstreamHits.Load() != 0 {
		t.Fatalf("expected fail-closed dry_run=true with 0 upstream writes, got resp=%+v hits=%d", previewResp, upstreamHits.Load())
	}
	if cfgStore.Get().EffectiveScoring().Scheduling.Mode != "auto" {
		t.Fatal("omitted dry_run preview must not mutate scheduling mode")
	}

	// Execute one live rollback to produce a trigger="rollback" audit batch.
	liveFalse := false
	liveResp, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
		RunID:  "apply-orig-p123",
		DryRun: &liveFalse,
	}, ForwardedAuth{AuthType: "bearer", BearerToken: "tok"})
	if err != nil || liveResp.RunID == "" {
		t.Fatalf("live rollback failed: resp=%+v err=%v", liveResp, err)
	}

	// 2. P1-2: Attempting to roll back a trigger="rollback" batch (both preview & live) -> ErrInvalidArgument (400)!
	if _, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
		RunID:  liveResp.RunID,
		DryRun: &liveFalse,
	}, ForwardedAuth{AuthType: "bearer", BearerToken: "tok"}); !errors.Is(err, telemetry.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument when recursively rolling back trigger=rollback batch, got %v", err)
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("recursive rollback rejection must issue 0 upstream calls, got %d total", upstreamHits.Load())
	}
}

func TestConcurrent_RollbackAndPin_ZeroOverwriteDryRun(t *testing.T) {
	rbInFlight := make(chan struct{})
	releaseRb := make(chan struct{})
	var rbSignaled atomic.Bool

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rbSignaled.CompareAndSwap(false, true) {
			close(rbInFlight)
			<-releaseRb
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	svc, _, _, store, cfgStore := newTestServiceHarness(t)
	svc.syncClient = NewSub2APIAdminClient(upstream.URL, "admin-key-stress")
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	svc.nowFunc = func() time.Time { return now }

	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.Scheduling.Mode = "auto"
	cfg.Scoring.Scheduling.PinnedAccountIDs = nil
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatal(err)
	}

	if err := store.AppendAudit(PriorityAuditRecord{
		RunID:      "apply-stress-1",
		ExecutedAt: now.Add(-time.Minute).Format(time.RFC3339),
		Trigger:    "auto",
		DryRun:     false,
		Changes: []PriorityApplyChange{
			{AccountID: 101, AccountName: "claude-01", OldPriority: 50, NewPriority: 1, Status: "applied", HTTPStatus: 200},
		},
	}); err != nil {
		t.Fatal(err)
	}

	telemetrySvc := telemetry.NewService(nil, cfgStore)
	mux := http.NewServeMux()
	NewHandler(svc, &stubEnabledChecker{enabled: true}).RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })
	telemetry.NewHandler(telemetrySvc, &stubEnabledChecker{enabled: true}).RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	liveFalse := false
	rbErrCh := make(chan error, 1)
	go func() {
		_, err := svc.RollbackScheduling(context.Background(), PriorityRollbackRequest{
			RunID:         "apply-stress-1",
			DryRun:        &liveFalse,
			PinRolledBack: true,
		}, ForwardedAuth{AuthType: "bearer", BearerToken: "tok"})
		rbErrCh <- err
	}()

	select {
	case <-rbInFlight:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for rollback to enter upstream call")
	}

	// Launch 20 concurrent POST /scheduling/pin + 10 concurrent partial PUT /config while rollback completes!
	var wg sync.WaitGroup
	errCh := make(chan error, 30)
	for i := 0; i < 20; i++ {
		accID := int64(201 + i)
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			body := fmt.Sprintf(`{"account_id":%d,"pinned":true}`, id)
			req := httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/pin", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer admin-jwt")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				errCh <- fmt.Errorf("pin %d returned %d: %s", id, w.Code, w.Body.String())
			}
		}(accID)
	}
	for i := 0; i < 10; i++ {
		refreshSec := 30 + i
		wg.Add(1)
		go func(sec int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"auto_refresh_seconds":%d}`, sec)
			req := httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/config", strings.NewReader(body))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				errCh <- fmt.Errorf("put config %d returned %d: %s", sec, w.Code, w.Body.String())
			}
		}(refreshSec)
	}

	// Release rollback mid-storm so rollback's dry_run + pin 101 races directly against the 30 HTTP writes.
	close(releaseRb)

	if err := <-rbErrCh; err != nil {
		t.Fatalf("RollbackScheduling failed: %v", err)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	// Hard invariants: Mode MUST be "dry_run" (never overwritten back to "auto"),
	// and PinnedAccountIDs MUST contain 101 AND all 201..220 both in memory and reloaded from disk!
	memCfg := cfgStore.Get().EffectiveScoring().Scheduling
	if memCfg.Mode != "dry_run" {
		t.Fatalf("RACE REGRESSION: scheduling.mode overwritten from dry_run to %q!", memCfg.Mode)
	}
	wantPinned := make([]int64, 0, 21)
	wantPinned = append(wantPinned, 101)
	for i := 0; i < 20; i++ {
		wantPinned = append(wantPinned, int64(201+i))
	}
	if len(memCfg.PinnedAccountIDs) != len(wantPinned) {
		t.Fatalf("lost pin updates in memory: got %d (%v), want %d", len(memCfg.PinnedAccountIDs), memCfg.PinnedAccountIDs, len(wantPinned))
	}
	for i, want := range wantPinned {
		if memCfg.PinnedAccountIDs[i] != want {
			t.Fatalf("pinned[%d] mismatch: got %d, want %d (all=%v)", i, memCfg.PinnedAccountIDs[i], want, memCfg.PinnedAccountIDs)
		}
	}

	// Reload from disk and assert 100% parity
	if err := cfgStore.Reload(); err != nil {
		t.Fatalf("reload config from disk failed: %v", err)
	}
	diskCfg := cfgStore.Get().EffectiveScoring().Scheduling
	if diskCfg.Mode != "dry_run" || len(diskCfg.PinnedAccountIDs) != len(wantPinned) {
		t.Fatalf("disk config mismatch after stress test: mode=%q pinned=%v", diskCfg.Mode, diskCfg.PinnedAccountIDs)
	}
}

type blockingOverviewRepo struct {
	*mockFeatureRepo
	blockOnce atomic.Bool
	entered   chan struct{}
	release   chan struct{}
}

func (r *blockingOverviewRepo) QueryAllActiveAccounts(ctx context.Context) ([]telemetry.AccountRuntimeRow, error) {
	if r.blockOnce.CompareAndSwap(true, false) {
		close(r.entered)
		<-r.release
	}
	return r.mockFeatureRepo.QueryAllActiveAccounts(ctx)
}

func TestOverviewCache_SetIfGenRejectsStaleWriteAfterPinInvalidation(t *testing.T) {
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	baseRepo := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 101, Name: "claude-01", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 10},
		},
	}
	blockRepo := &blockingOverviewRepo{
		mockFeatureRepo: baseRepo,
		entered:         make(chan struct{}),
		release:         make(chan struct{}),
	}
	blockRepo.blockOnce.Store(true)

	var teleInvalidations atomic.Int64
	svc := NewService(blockRepo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.SetOnPriorityApplied(func() { teleInvalidations.Add(1) })

	// 1. Start in-flight GetOverview that blocks inside QueryAllActiveAccounts (before Pin).
	ovDone := make(chan *ScoringOverviewResponse, 1)
	ovErr := make(chan error, 1)
	go func() {
		resp, err := svc.GetOverview(context.Background(), OverviewFilter{})
		ovDone <- resp
		ovErr <- err
	}()
	<-blockRepo.entered

	// 2. While GetOverview is in-flight, pin account 101 -> clears overviewCache and bumps gen!
	pinTrue := true
	pinResp, err := svc.SetAccountPinned(context.Background(), SchedulingPinRequest{
		AccountID: 101,
		Pinned:    &pinTrue,
		Reason:    "invalidate in-flight",
	}, ForwardedAuth{AuthType: "bearer"})
	if err != nil || !pinResp.Changed {
		t.Fatalf("SetAccountPinned failed: resp=%+v err=%v", pinResp, err)
	}
	if teleInvalidations.Load() != 1 {
		t.Fatalf("expected 1 telemetry cache invalidation on changed pin, got %d", teleInvalidations.Load())
	}

	// 3. Unblock stale in-flight GetOverview -> SetIfGen MUST reject writing stale result to cache!
	close(blockRepo.release)
	if err := <-ovErr; err != nil {
		t.Fatalf("in-flight GetOverview failed: %v", err)
	}
	<-ovDone

	if _, cached := svc.overviewCache.Get(overviewCacheKeyFull); cached {
		t.Fatal("regression: stale in-flight GetOverview overwrote invalidated overviewCache!")
	}

	// Next GetOverview computes fresh snapshot reflecting Pinned=true and caches it.
	freshOv, err := svc.GetOverview(context.Background(), OverviewFilter{})
	if err != nil {
		t.Fatalf("fresh GetOverview failed: %v", err)
	}
	if len(freshOv.Accounts) != 1 || !freshOv.Accounts[0].Pinned {
		t.Fatalf("expected fresh overview to show account 101 pinned=true, got %+v", freshOv.Accounts)
	}

	// 4. P2-7: Idempotent no-op pin (already pinned) MUST NOT invalidate caches or write disk!
	cfgPath := filepath.Join(tmpDir, "account-quality.json")
	infoBefore, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	genBefore := svc.overviewCache.Gen()
	noopResp, err := svc.SetAccountPinned(context.Background(), SchedulingPinRequest{
		AccountID: 101,
		Pinned:    &pinTrue,
	}, ForwardedAuth{AuthType: "bearer"})
	if err != nil || noopResp.Changed || !noopResp.Pinned || noopResp.PinnedCount != 1 {
		t.Fatalf("expected idempotent no-op pin response, got resp=%+v err=%v", noopResp, err)
	}
	if svc.overviewCache.Gen() != genBefore {
		t.Fatalf("idempotent no-op pin must NOT invalidate overviewCache (gen %d -> %d)", genBefore, svc.overviewCache.Gen())
	}
	if teleInvalidations.Load() != 1 {
		t.Fatalf("idempotent no-op pin must NOT trigger telemetry cache invalidation, got %d", teleInvalidations.Load())
	}
	infoAfter, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !infoAfter.ModTime().Equal(infoBefore.ModTime()) {
		t.Fatalf("idempotent no-op pin must skip disk write/fsync (mtime changed %v -> %v)", infoBefore.ModTime(), infoAfter.ModTime())
	}
}
