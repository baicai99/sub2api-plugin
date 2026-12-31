package alerting

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type capturedWebhook struct {
	mu      sync.Mutex
	batches []map[string]any
}

func (c *capturedWebhook) add(raw []byte) {
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		c.mu.Lock()
		c.batches = append(c.batches, m)
		c.mu.Unlock()
	}
}

func (c *capturedWebhook) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.batches)
}

func (c *capturedWebhook) last() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.batches) == 0 {
		return nil
	}
	return c.batches[len(c.batches)-1]
}

func waitForCount(t *testing.T, cap *capturedWebhook, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cap.count() >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d webhook deliveries, got %d", want, cap.count())
}

func TestEngine_StateMachineAggregationAndStormControl(t *testing.T) {
	cap := &capturedWebhook{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	guard, _ := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := NewDispatcher(store, guard, logger)
	disp.Start()
	defer disp.Shutdown(5 * time.Second)

	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	eng.nowFunc = func() time.Time { return now }

	// Enable policy & create webhook channel.
	en := true
	cd := 30
	maxH := 5
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{
		Enabled:          &en,
		CooldownMinutes:  &cd,
		MaxAlertsPerHour: &maxH,
	}); err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}
	if _, err := eng.CreateChannel(ChannelUpsertRequest{
		Name:        "Ops Hook",
		Type:        ChannelTypeWebhook,
		WebhookURL:  srv.URL + "/hook",
		AuthMode:    AuthModeNone,
		MinSeverity: SeverityInfo,
	}); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	// 1. Single-tick 25 dead accounts -> aggregated into 1 card (15 visible + overflow_count=10).
	// Also verify account_auth_dead suppresses duplicate burst_hard_error on same account!
	accs := make([]AccountSignal, 0, 25)
	for i := 1; i <= 25; i++ {
		accs = append(accs, AccountSignal{
			AccountID:              int64(i),
			Name:                   fmt.Sprintf("acc-%02d", i),
			Platform:               "anthropic",
			Status:                 "active",
			Schedulable:            true,
			ConfirmedAuthDead:      true,
			ShortAuthErrors:        4,
			BurstVisibleHardErrors: 6, // would trigger burst_hard_error if not suppressed by auth_dead
			BurstSuccesses:         0,
		})
	}
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts:   accs,
	})
	waitForCount(t, cap, 1, 3*time.Second)
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatalf("dispatcher did not become idle after batch 1")
	}

	b1 := cap.last()
	if int(b1["total_events"].(float64)) != 25 || int(b1["overflow_count"].(float64)) != 10 {
		t.Fatalf("expected total=25 overflow=10 (no duplicate burst_hard_error), got total=%v overflow=%v",
			b1["total_events"], b1["overflow_count"])
	}
	events1 := b1["events"].([]any)
	if len(events1) != MaxBatchEvents {
		t.Fatalf("expected %d visible events, got %d", MaxBatchEvents, len(events1))
	}

	// 2. Recovery bypasses cooldown_minutes! Recover acc-01 only 1 minute later (< 30m cooldown).
	now = now.Add(1 * time.Minute)
	accs[0].ConfirmedAuthDead = false
	accs[0].ShortSuccesses = 3
	accs[0].ShortAuthErrors = 0
	accs[0].BurstVisibleHardErrors = 0
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts:   accs,
	})
	waitForCount(t, cap, 2, 3*time.Second)
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatalf("dispatcher did not become idle after batch 2")
	}
	b2 := cap.last()
	if b2["batch_kind"] != ActionResolved {
		t.Fatalf("expected recovery batch bypassing cooldown, got batch_kind=%v", b2["batch_kind"])
	}

	// 3. Re-fire acc-01 inside cooldown (5m later) -> suppressed by cooldown_minutes!
	now = now.Add(4 * time.Minute)
	accs[0].ConfirmedAuthDead = true
	accs[0].ShortSuccesses = 0
	accs[0].ShortAuthErrors = 3
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts:   accs,
	})
	time.Sleep(80 * time.Millisecond)
	if cap.count() != 2 {
		t.Fatalf("expected re-fire inside cooldown to be suppressed, got count=%d", cap.count())
	}

	// 4. Test remaining 5 event types (balance_exhausted, dry-run ttft_circuit_break 3-tick confirm,
	// group_capacity_risk, burst_hard_error, auto_apply_failure).
	now = now.Add(35 * time.Minute)
	ttftMs := 19000
	gid := int64(21)
	mixSnap := HealthSnapshot{
		ObservedAt: now,
		Trigger:    "auto",
		Mode:       "dry_run", // dry_run confirm ticks test for TTFT
		OpsEnabled: true,
		Accounts: []AccountSignal{
			{
				AccountID:          101,
				Name:               "bal-dead",
				Platform:           "openai",
				Status:             "active",
				Schedulable:        true,
				IsBalanceExhausted: true,
			},
			{
				AccountID:                    102,
				Name:                         "ttft-slow",
				Platform:                     "anthropic",
				Status:                       "active",
				Schedulable:                  true,
				SevereTTFTCircuitBreak:       true,
				ShortTTFTAvgMs:               &ttftMs,
				TTFTCircuitBreakAvgMs:        15000,
				TTFTCircuitBreakConfirmTicks: 3,
			},
			{
				AccountID:              103,
				Name:                   "burst-err",
				Platform:               "openai",
				Status:                 "active",
				Schedulable:            true,
				BurstVisibleHardErrors: 5,
				BurstSuccesses:         0,
			},
		},
		Groups: []GroupSignal{
			{
				GroupKey:            "group:21",
				GroupID:             &gid,
				DisplayName:         "Group #21",
				TotalActiveAccounts: 4,
				AvailableAccounts:   1, // <= min_available_accounts(1) & 25% < 30%
			},
		},
		AutoApplyError:      "upstream_auth_failed_401",
		AutoApplyHTTPStatus: 401,
		AutoApplyEligible:   3,
		AutoApplyApplied:    0,
		AutoApplyFailed:     3,
	}
	legacyGroupConfirmation(t, eng)
	// Tick 1: balance + group + burst + auto_apply fire (TTFT pending_confirm=1/3).
	eng.EvaluateSnapshot(mixSnap)
	waitForCount(t, cap, 3, 3*time.Second)
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatalf("dispatcher did not become idle after batch 3")
	}

	// Tick 2: TTFT pending_confirm=2/3 (no new alert).
	now = now.Add(1 * time.Minute)
	mixSnap.ObservedAt = now
	eng.EvaluateSnapshot(mixSnap)

	// Tick 3: TTFT pending_confirm=3/3 -> fires!
	now = now.Add(1 * time.Minute)
	mixSnap.ObservedAt = now
	eng.EvaluateSnapshot(mixSnap)
	waitForCount(t, cap, 4, 3*time.Second)
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatalf("dispatcher did not become idle after batch 4")
	}

	// 5. Silenced window: fire new entity during silence -> NO outbound, then recover during silence -> NO phantom recovery!
	silStr := now.Add(2 * time.Hour).Format(time.RFC3339)
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{
		SilencedUntilSet: true,
		SilencedUntil:    &silStr,
	}); err != nil {
		t.Fatalf("set silence: %v", err)
	}
	now = now.Add(1 * time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{
			{AccountID: 201, Name: "silenced-acc", Status: "active", Schedulable: true, ConfirmedAuthDead: true, ShortAuthErrors: 5},
		},
	})
	// Unsilence and immediately recover acc 201 -> MUST NOT emit phantom recovery because notified_in_episode==false!
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{
		SilencedUntilSet: true,
		SilencedUntil:    nil,
	}); err != nil {
		t.Fatalf("clear silence: %v", err)
	}
	now = now.Add(1 * time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{
			{AccountID: 201, Name: "silenced-acc", Status: "active", Schedulable: true, ConfirmedAuthDead: false, ShortSuccesses: 4},
		},
	})
	time.Sleep(80 * time.Millisecond)
	if cap.count() != 4 {
		t.Fatalf("phantom recovery emitted for never-notified silenced entity! count=%d", cap.count())
	}

	// 6. Hourly quota persistence across Engine restart (max_alerts_per_hour = 5;
	// Batch 2 was ActionResolved and is exempt from hourly quota, so 3 firing slots were persisted -> 2 more firing batches allowed!).
	eng2, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine restart: %v", err)
	}
	eng2.nowFunc = func() time.Time { return now }

	// 4th firing slot succeeds (cap.count = 5).
	now = now.Add(1 * time.Minute)
	eng2.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{
			{AccountID: 301, Name: "quota-4", Status: "active", Schedulable: true, ConfirmedAuthDead: true, ShortAuthErrors: 3},
		},
	})
	waitForCount(t, cap, 5, 3*time.Second)
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatalf("dispatcher did not become idle after batch 5")
	}

	// 5th firing slot succeeds (cap.count = 6).
	now = now.Add(1 * time.Minute)
	eng2.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{
			{AccountID: 302, Name: "quota-5", Status: "active", Schedulable: true, ConfirmedAuthDead: true, ShortAuthErrors: 3},
		},
	})
	waitForCount(t, cap, 6, 3*time.Second)
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatalf("dispatcher did not become idle after batch 6")
	}

	// 6th firing slot in same hour MUST be suppressed_rate_limit!
	now = now.Add(1 * time.Minute)
	eng2.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{
			{AccountID: 303, Name: "quota-6-blocked", Status: "active", Schedulable: true, ConfirmedAuthDead: true, ShortAuthErrors: 3},
		},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatalf("dispatcher did not become idle")
	}
	if cap.count() != 6 {
		t.Fatalf("hourly quota failed to persist across restart: got count=%d, want 6", cap.count())
	}
	rlHist, err := store.ListHistory(HistoryFilter{Statuses: []string{StatusSuppressedRateLimit}})
	if err != nil || rlHist.Total < 1 {
		t.Fatalf("expected suppressed_rate_limit history entry, got total=%d err=%v", rlHist.Total, err)
	}
}

func TestEngine_HealthInspectAutoModeTTFTDryRunAndNoNeedlessWrites(t *testing.T) {
	cap := &capturedWebhook{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	guard, _ := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := NewDispatcher(store, guard, logger)
	disp.Start()
	defer disp.Shutdown(5 * time.Second)

	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	eng.nowFunc = func() time.Time { return now }

	en := true
	_, _ = eng.UpdatePolicy(PolicyUpdateRequest{Enabled: &en})
	_, _ = eng.CreateChannel(ChannelUpsertRequest{
		Name:        "TTFT Hook",
		Type:        ChannelTypeWebhook,
		WebhookURL:  srv.URL + "/hook",
		AuthMode:    AuthModeNone,
		MinSeverity: SeverityInfo,
	})

	ttftMs := 18500
	makeSnap := func(ts time.Time) HealthSnapshot {
		return HealthSnapshot{
			ObservedAt: ts,
			Trigger:    "health_inspect",
			Mode:       "auto", // Degraded auto -> health_inspect MUST use dry-run confirm ticks!
			OpsEnabled: true,
			Accounts: []AccountSignal{{
				AccountID:                    55,
				Name:                         "slow-acc",
				Platform:                     "anthropic",
				Status:                       "active",
				Schedulable:                  true,
				SevereTTFTCircuitBreak:       true,
				CircuitBrokenByPlugin:        false,
				ShortTTFTAvgMs:               &ttftMs,
				TTFTCircuitBreakAvgMs:        15000,
				TTFTCircuitBreakConfirmTicks: 3,
			}},
		}
	}

	// Tick 1 & Tick 2: pending_confirm=1/3 and 2/3 -> no alert yet.
	eng.EvaluateSnapshot(makeSnap(now))
	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(makeSnap(now))
	time.Sleep(50 * time.Millisecond)
	if cap.count() != 0 {
		t.Fatalf("expected 0 alerts before 3rd confirm tick, got %d", cap.count())
	}

	// Tick 3: pending_confirm=3/3 -> FIRES!
	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(makeSnap(now))
	waitForCount(t, cap, 1, 3*time.Second)
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatalf("dispatcher did not become idle after tick 3")
	}

	// Disable ttft_circuit_break rule temporarily to verify Tick 4 does NOT increment PendingConfirmTicks or rewrite state.json.
	ruleOff := false
	_, _ = eng.UpdatePolicy(PolicyUpdateRequest{
		Rules: map[string]RulePatchInput{
			EventTTFTCircuitBreak: {Enabled: &ruleOff},
		},
	})
	beforeStat, err := os.Stat(store.StatePath())
	if err != nil {
		t.Fatalf("stat state.json: %v", err)
	}
	time.Sleep(20 * time.Millisecond)

	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(makeSnap(now))

	eng.mu.Lock()
	st := eng.state.Entities[EventTTFTCircuitBreak+":account:55"]
	eng.mu.Unlock()
	if st.PendingConfirmTicks != 3 {
		t.Fatalf("expected PendingConfirmTicks capped at 3 once firing, got %d", st.PendingConfirmTicks)
	}
	afterStat, err := os.Stat(store.StatePath())
	if err != nil {
		t.Fatalf("stat state.json after tick 4: %v", err)
	}
	if !afterStat.ModTime().Equal(beforeStat.ModTime()) {
		t.Fatalf("state.json was needlessly rewritten while already firing with no state change")
	}
}

func TestEngine_BatchAggregateFalseQuotaAndQueueFullRollback(t *testing.T) {
	cap := &capturedWebhook{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	guard, _ := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := NewDispatcher(store, guard, logger)
	disp.Start()
	defer disp.Shutdown(5 * time.Second)

	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	now := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)
	eng.nowFunc = func() time.Time { return now }

	en := true
	aggFalse := false
	maxH := 5
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{
		Enabled:          &en,
		BatchAggregate:   &aggFalse,
		MaxAlertsPerHour: &maxH,
	}); err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}
	if _, err := eng.CreateChannel(ChannelUpsertRequest{
		Name:        "Unaggregated Hook",
		Type:        ChannelTypeWebhook,
		WebhookURL:  srv.URL + "/hook",
		AuthMode:    AuthModeNone,
		MinSeverity: SeverityInfo,
	}); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	// 6 dead accounts in 1 tick with BatchAggregate=false & MaxAlertsPerHour=5:
	// First 5 pass quota and enqueue; 6th hits rate limit and MUST NOT be marked NotifiedInEpisode!
	accs := make([]AccountSignal, 0, 6)
	for i := 1; i <= 6; i++ {
		accs = append(accs, AccountSignal{
			AccountID:         int64(i),
			Name:              fmt.Sprintf("acc-%d", i),
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: true,
			ShortAuthErrors:   3,
		})
	}
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts:   accs,
	})
	waitForCount(t, cap, 5, 3*time.Second)
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatalf("dispatcher did not become idle after 5 batches")
	}

	eng.mu.Lock()
	notifiedCount := 0
	var unnotifiedID int64
	for i := 1; i <= 6; i++ {
		st := eng.state.Entities[fmt.Sprintf("%s:account:%d", EventAccountAuthDead, i)]
		if st.NotifiedInEpisode {
			notifiedCount++
		} else {
			unnotifiedID = int64(i)
		}
	}
	eng.mu.Unlock()
	if notifiedCount != 5 || unnotifiedID == 0 {
		t.Fatalf("expected exactly 5 notified & 1 unnotified entity, got notified=%d unnotifiedID=%d", notifiedCount, unnotifiedID)
	}

	// Recover the 6th (rate-limited, never-notified) account after quota resets -> MUST NOT emit phantom recovery!
	now = now.Add(65 * time.Minute)
	accs[unnotifiedID-1].ConfirmedAuthDead = false
	accs[unnotifiedID-1].ShortSuccesses = 3
	accs[unnotifiedID-1].ShortAuthErrors = 0
	// Keep the other 5 firing? No, disable cooldown reminder by advancing only 2m? Better: test with cooldown=1440m or just inspect action=resolved!
	// Even simpler: keep other 5 dead & increase cooldown to 120m first so they don't remind at +65m.
	cd120 := 120
	_, _ = eng.UpdatePolicy(PolicyUpdateRequest{CooldownMinutes: &cd120})
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts:   accs,
	})
	time.Sleep(80 * time.Millisecond)
	if cap.count() != 5 {
		t.Fatalf("phantom recovery emitted for rate-limited unqueued entity #%d! count=%d", unnotifiedID, cap.count())
	}

	// Queue-full rollback test: unstarted dispatcher filled to cap=256 -> Enqueue returns false -> quota & notifiedKeys rolled back!
	storeFull, _ := NewStore(t.TempDir())
	dispFull := NewDispatcher(storeFull, guard, logger)
	// Fill queue completely without starting workers.
	for i := 0; i < DispatchQueueCap; i++ {
		dispFull.Enqueue(DispatchJob{Channel: Channel{ID: "fill", Type: ChannelTypeWebhook}})
	}
	engFull, _ := NewEngine(storeFull, dispFull, logger)
	engFull.nowFunc = func() time.Time { return now }
	_, _ = engFull.UpdatePolicy(PolicyUpdateRequest{Enabled: &en, MaxAlertsPerHour: &maxH})
	_, _ = engFull.CreateChannel(ChannelUpsertRequest{
		Name:        "Full Hook",
		Type:        ChannelTypeWebhook,
		WebhookURL:  srv.URL + "/hook",
		AuthMode:    AuthModeNone,
		MinSeverity: SeverityInfo,
	})
	engFull.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:         901,
			Name:              "qf-acc",
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: true,
			ShortAuthErrors:   3,
		}},
	})
	engFull.mu.Lock()
	hourlyLen := len(engFull.state.HourlySentTimestamps)
	qfState := engFull.state.Entities[EventAccountAuthDead+":account:901"]
	engFull.mu.Unlock()
	if hourlyLen != 0 {
		t.Fatalf("expected hourly quota rolled back to 0 on queue-full, got %d", hourlyLen)
	}
	if qfState.NotifiedInEpisode || qfState.LastNotifiedAt != nil {
		t.Fatalf("expected notifiedKeys rolled back on queue-full, got %+v", qfState)
	}
}

func TestEngine_GroupDisplayNameUpgradePreservesDedupeEpisode(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	cap := &capturedWebhook{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guard, err := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	disp := NewDispatcher(store, guard, logger)
	disp.Start()
	defer disp.Shutdown(3 * time.Second)

	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatal(err)
	}
	eng.nowFunc = func() time.Time { return now }

	en := true
	cd := 60
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{Enabled: &en, CooldownMinutes: &cd}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.CreateChannel(ChannelUpsertRequest{
		Name:        "Group Hook",
		Type:        ChannelTypeWebhook,
		WebhookURL:  srv.URL + "/hook",
		AuthMode:    AuthModeNone,
		MinSeverity: SeverityInfo,
	}); err != nil {
		t.Fatal(err)
	}

	gid := int64(21)
	legacyGroupConfirmation(t, eng)
	// Tick 1: Legacy DisplayName "Group #21" fires alert
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Groups: []GroupSignal{{
			GroupKey:            "group:21",
			GroupID:             &gid,
			DisplayName:         "Group #21",
			TotalActiveAccounts: 2,
			AvailableAccounts:   0,
			DeadAccounts:        2,
		}},
	})
	waitForCount(t, cap, 1, 2*time.Second)
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatalf("dispatcher did not become idle after group alert")
	}

	stateKey := EventGroupCapacityRisk + ":group:21"
	eng.mu.Lock()
	st1 := eng.state.Entities[stateKey]
	eng.mu.Unlock()
	if !st1.NotifiedInEpisode || st1.FirstFiredAt == nil {
		t.Fatalf("expected firing state with FirstFiredAt, got %+v", st1)
	}
	origFirstFired := *st1.FirstFiredAt

	// Tick 2 (5m later): DisplayName upgraded to real groups.name "Claude Pro 正式组" with SAME GroupKey "group:21"
	now = now.Add(5 * time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Groups: []GroupSignal{{
			GroupKey:            "group:21",
			GroupID:             &gid,
			DisplayName:         "Claude Pro 正式组",
			TotalActiveAccounts: 2,
			AvailableAccounts:   0,
			DeadAccounts:        2,
		}},
	})
	time.Sleep(60 * time.Millisecond)

	// Must NOT emit duplicate firing alert, must preserve FirstFiredAt & NotifiedInEpisode, and refresh EntityName
	if cap.count() != 1 {
		t.Fatalf("renaming group DisplayName must not reset dedupe episode or emit duplicate alert, got %d deliveries", cap.count())
	}
	eng.mu.Lock()
	st2 := eng.state.Entities[stateKey]
	eng.mu.Unlock()
	if !st2.NotifiedInEpisode || st2.FirstFiredAt == nil || !st2.FirstFiredAt.Equal(origFirstFired) {
		t.Fatalf("expected FirstFiredAt & NotifiedInEpisode preserved, got %+v", st2)
	}
	if st2.EntityName != "Claude Pro 正式组" {
		t.Fatalf("expected EntityName refreshed to real group name, got %q", st2.EntityName)
	}

	// Verify formatAccountGroupLabel prefers real group name and falls back to 分组 #N
	if got := formatAccountGroupLabel([]string{"Claude Pro 正式组"}, []int64{21}, "anthropic"); got != "Claude Pro 正式组" {
		t.Fatalf("expected real group name label, got %q", got)
	}
	if got := formatAccountGroupLabel(nil, []int64{21}, "anthropic"); got != "分组 #21" {
		t.Fatalf("expected fallback group label 分组 #21, got %q", got)
	}
}

func setupTestEngine(t *testing.T, handler http.HandlerFunc, now *time.Time) (*Engine, *Dispatcher, *Store, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	guard, err := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatalf("NewSSRFGuard: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := NewDispatcher(store, guard, logger)
	disp.retryBackoffs = []time.Duration{2 * time.Millisecond, 4 * time.Millisecond}
	disp.Start()
	t.Cleanup(func() { disp.Shutdown(5 * time.Second) })

	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.nowFunc = func() time.Time { return *now }

	en := true
	cd := 30
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{Enabled: &en, CooldownMinutes: &cd}); err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}
	if _, err := eng.CreateChannel(ChannelUpsertRequest{
		Name:        "AC10 Hook",
		Type:        ChannelTypeWebhook,
		WebhookURL:  srv.URL + "/hook",
		AuthMode:    AuthModeNone,
		MinSeverity: SeverityInfo,
	}); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}
	return eng, disp, store, srv
}

func TestAlerting_AutoApplyFailure_NoFakeRecoveryAndThrottledProbe(t *testing.T) {
	cap := &capturedWebhook{}
	now := time.Date(2026, 12, 29, 1, 0, 0, 0, time.UTC)
	eng, disp, _, _ := setupTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}, &now)

	// 1. Key 401 triggers auto_apply_failure (critical).
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt:          now,
		Trigger:             "auto",
		Mode:                "auto",
		OpsEnabled:          true,
		AutoApplyError:      "upstream_auth_failed_401",
		AutoApplyHTTPStatus: 401,
		AutoApplyEligible:   3,
		AutoApplyApplied:    0,
		AutoApplyFailed:     3,
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 1 {
		t.Fatalf("expected 1 firing alert, got %d", cap.count())
	}
	if cap.last()["batch_kind"] != ActionFiring || cap.last()["highest_severity"] != SeverityCritical {
		t.Fatalf("expected critical firing batch, got %+v", cap.last())
	}
	if !eng.IsEntityFiring(EventAutoApplyFailure, autoApplyEntityKey) {
		t.Fatalf("expected auto_apply_failure to be firing")
	}

	// 2. Three consecutive no-op auto ticks (Eligible=0, AutoApplyHealthVerified=false) -> ZERO fake recovery, ZERO duplicate firing!
	for i := 1; i <= 3; i++ {
		now = now.Add(time.Minute)
		eng.EvaluateSnapshot(HealthSnapshot{
			ObservedAt:              now,
			Trigger:                 "auto",
			Mode:                    "auto",
			OpsEnabled:              true,
			AutoApplyEligible:       0,
			AutoApplyApplied:        0,
			AutoApplyFailed:         0,
			AutoApplyHealthVerified: false,
		})
		if !disp.WaitIdle(3 * time.Second) {
			t.Fatal("dispatcher did not become idle")
		}
		if cap.count() != 1 {
			t.Fatalf("tick %d: fake recovery or duplicate alert emitted on unverified no-op tick; count=%d", i, cap.count())
		}
		if !eng.IsEntityFiring(EventAutoApplyFailure, autoApplyEntityKey) {
			t.Fatalf("tick %d: auto_apply_failure must remain firing until verified", i)
		}
	}

	// 3. Throttled upstream VerifyAdminAPIKey probe passes (AutoApplyHealthVerified=true, Eligible=0) -> 1 ActionResolved!
	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt:              now,
		Trigger:                 "auto",
		Mode:                    "auto",
		OpsEnabled:              true,
		AutoApplyEligible:       0,
		AutoApplyApplied:        0,
		AutoApplyFailed:         0,
		AutoApplyHealthVerified: true,
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 2 {
		t.Fatalf("expected 1 ActionResolved after AutoApplyHealthVerified=true, got count=%d", cap.count())
	}
	if cap.last()["batch_kind"] != ActionResolved {
		t.Fatalf("expected batch_kind=resolved, got %v", cap.last()["batch_kind"])
	}
	if eng.IsEntityFiring(EventAutoApplyFailure, autoApplyEntityKey) {
		t.Fatalf("expected auto_apply_failure to be OK after verified probe")
	}

	// 4. Second episode: fail, then recover via real write (Applied > 0, AutoApplyHealthVerified=false) -> ActionResolved!
	now = now.Add(35 * time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt:        now,
		Trigger:           "auto",
		Mode:              "auto",
		OpsEnabled:        true,
		AutoApplyEligible: 2,
		AutoApplyApplied:  1,
		AutoApplyFailed:   1,
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 3 || !eng.IsEntityFiring(EventAutoApplyFailure, autoApplyEntityKey) {
		t.Fatalf("expected partial failure to fire auto_apply_failure, count=%d", cap.count())
	}

	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt:        now,
		Trigger:           "auto",
		Mode:              "auto",
		OpsEnabled:        true,
		AutoApplyEligible: 1,
		AutoApplyApplied:  1,
		AutoApplyFailed:   0,
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 4 || cap.last()["batch_kind"] != ActionResolved || eng.IsEntityFiring(EventAutoApplyFailure, autoApplyEntityKey) {
		t.Fatalf("expected Applied>0 to resolve auto_apply_failure, count=%d last=%v", cap.count(), cap.last())
	}
}

func TestAlerting_AutoApplyFailure_DryRunSilentConvergeAndEvalNilAndMissingKey(t *testing.T) {
	cap := &capturedWebhook{}
	now := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC)
	eng, disp, store, _ := setupTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}, &now)

	// Pre-fire account_auth_dead on account:10 so we verify evalRes==nil snapshot does NOT clobber account entities.
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:         10,
			Name:              "acc-10",
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: true,
			ShortAuthErrors:   4,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 1 || !eng.IsEntityFiring(EventAccountAuthDead, "account:10") {
		t.Fatalf("expected account:10 firing, count=%d", cap.count())
	}

	// 1. DB/eval failure minimal snapshot (Accounts=nil, Groups=nil) triggers auto_apply_failure WITHOUT closing account:10!
	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt:     now,
		Trigger:        "auto",
		Mode:           "auto",
		Accounts:       nil,
		Groups:         nil,
		AutoApplyError: "db_query_failed",
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 2 || cap.last()["highest_severity"] != SeverityCritical {
		t.Fatalf("expected auto_apply_failure critical alert on evalRes==nil, count=%d last=%v", cap.count(), cap.last())
	}
	if !eng.IsEntityFiring(EventAutoApplyFailure, autoApplyEntityKey) {
		t.Fatalf("expected auto_apply_failure firing")
	}
	if !eng.IsEntityFiring(EventAccountAuthDead, "account:10") {
		t.Fatalf("evalRes==nil minimal snapshot must NOT touch/close account entities")
	}
	if diag := eng.Diagnostics(now); diag.FiringCount != 2 {
		t.Fatalf("expected FiringCount=2, got %d", diag.FiringCount)
	}

	// 2. Switch to dry_run (health_inspect, AutoApplyError="") -> silently converges auto_apply_failure with ZERO recovery notification!
	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:         10,
			Name:              "acc-10",
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: true,
			ShortAuthErrors:   4,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 2 {
		t.Fatalf("switching to dry_run must NOT emit misleading recovery alert, count=%d", cap.count())
	}
	if eng.IsEntityFiring(EventAutoApplyFailure, autoApplyEntityKey) {
		t.Fatalf("expected auto_apply_failure silently converged to OK on dry_run")
	}
	if diag := eng.Diagnostics(now); diag.FiringCount != 1 {
		t.Fatalf("expected FiringCount=1 after silent converge, got %d", diag.FiringCount)
	}

	// 3. Missing key (health_inspect + Mode=auto + AutoApplyError=admin_credential_required) -> fires critical!
	now = now.Add(35 * time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt:     now,
		Trigger:        "health_inspect",
		Mode:           "auto",
		AutoApplyError: "admin_credential_required",
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 3 || cap.last()["highest_severity"] != SeverityCritical {
		t.Fatalf("expected critical alert for admin_credential_required via health_inspect, count=%d last=%v", cap.count(), cap.last())
	}
	if !eng.IsEntityFiring(EventAutoApplyFailure, autoApplyEntityKey) {
		t.Fatalf("expected auto_apply_failure firing for admin_credential_required")
	}

	// 4. Direct ConvergeAutoApplyFailure("plugin_disabled") silently clears firing & persists to disk with 0 notifications.
	eng.ConvergeAutoApplyFailure("plugin_disabled")
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 3 {
		t.Fatalf("ConvergeAutoApplyFailure must emit 0 notifications, count=%d", cap.count())
	}
	if eng.IsEntityFiring(EventAutoApplyFailure, autoApplyEntityKey) {
		t.Fatalf("expected auto_apply_failure converged to OK")
	}
	reloaded := store.LoadState(nil)
	if st := reloaded.Entities[EventAutoApplyFailure+":"+autoApplyEntityKey]; st.State != EntityStateOK {
		t.Fatalf("expected converged OK persisted on disk, got state=%q", st.State)
	}
}

func TestAlerting_SeverityEscalationPiercesCooldown(t *testing.T) {
	cap := &capturedWebhook{}
	now := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	eng, disp, _, _ := setupTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}, &now)

	gid := int64(21)
	stateKey := EventGroupCapacityRisk + ":group:21"

	legacyGroupConfirmation(t, eng)
	// T=0: Group #21 degrades to SPOF (1/4 available -> high).
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Groups: []GroupSignal{{
			GroupKey:            "group:21",
			GroupID:             &gid,
			DisplayName:         "Group #21",
			TotalActiveAccounts: 4,
			AvailableAccounts:   1,
			DeadAccounts:        3,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 1 || cap.last()["highest_severity"] != SeverityHigh {
		t.Fatalf("expected 1 high alert for SPOF, count=%d sev=%v", cap.count(), cap.last()["highest_severity"])
	}
	eng.mu.Lock()
	maxSev1 := eng.state.Entities[stateKey].MaxNotifiedSeverity
	eng.mu.Unlock()
	if maxSev1 != SeverityHigh {
		t.Fatalf("expected MaxNotifiedSeverity=high after delivery, got %q", maxSev1)
	}

	// T=2m (well inside 30m cooldown): Group #21 drops to 0/4 available (critical) -> MUST pierce cooldown immediately!
	now = now.Add(2 * time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Groups: []GroupSignal{{
			GroupKey:            "group:21",
			GroupID:             &gid,
			DisplayName:         "Group #21",
			TotalActiveAccounts: 4,
			AvailableAccounts:   0,
			DeadAccounts:        4,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 2 {
		t.Fatalf("expected critical escalation to pierce 30m cooldown, got count=%d", cap.count())
	}
	last := cap.last()
	if last["highest_severity"] != SeverityCritical {
		t.Fatalf("expected critical severity, got %v", last["highest_severity"])
	}
	evs := last["events"].([]any)
	details := evs[0].(map[string]any)["details"].(map[string]any)
	if details["escalated_from"] != SeverityHigh {
		t.Fatalf("expected details.escalated_from=high, got %v", details["escalated_from"])
	}
	eng.mu.Lock()
	maxSev2 := eng.state.Entities[stateKey].MaxNotifiedSeverity
	eng.mu.Unlock()
	if maxSev2 != SeverityCritical {
		t.Fatalf("expected MaxNotifiedSeverity=critical after confirmed delivery, got %q", maxSev2)
	}

	// T=4m & T=6m: Oscillate critical -> high -> critical inside cooldown -> NO storm because MaxNotifiedSeverity is already critical!
	now = now.Add(2 * time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Groups: []GroupSignal{{
			GroupKey:            "group:21",
			GroupID:             &gid,
			DisplayName:         "Group #21",
			TotalActiveAccounts: 4,
			AvailableAccounts:   1,
			DeadAccounts:        3,
		}},
	})
	now = now.Add(2 * time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Groups: []GroupSignal{{
			GroupKey:            "group:21",
			GroupID:             &gid,
			DisplayName:         "Group #21",
			TotalActiveAccounts: 4,
			AvailableAccounts:   0,
			DeadAccounts:        4,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 2 {
		t.Fatalf("critical<->high oscillation must NOT spam alerts inside cooldown, got count=%d", cap.count())
	}

	// Silence window MUST still suppress severity escalation.
	gid2 := int64(22)
	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Groups: []GroupSignal{{
			GroupKey:            "group:22",
			GroupID:             &gid2,
			DisplayName:         "Group #22",
			TotalActiveAccounts: 4,
			AvailableAccounts:   1,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 3 {
		t.Fatalf("expected Group #22 initial high alert, count=%d", cap.count())
	}
	silStr := now.Add(time.Hour).Format(time.RFC3339)
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{SilencedUntilSet: true, SilencedUntil: &silStr}); err != nil {
		t.Fatalf("set silence: %v", err)
	}
	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Groups: []GroupSignal{{
			GroupKey:            "group:22",
			GroupID:             &gid2,
			DisplayName:         "Group #22",
			TotalActiveAccounts: 4,
			AvailableAccounts:   0,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 3 {
		t.Fatalf("escalation must still respect active silence window, got count=%d", cap.count())
	}
}

func TestAlerting_AsyncDeliveryFailureBackoffNoGhostRecovery(t *testing.T) {
	var failWebhook sync.Mutex
	shouldFail := true
	var attempts int
	cap := &capturedWebhook{}

	now := time.Date(2026, 12, 29, 4, 0, 0, 0, time.UTC)
	eng, disp, _, _ := setupTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		failWebhook.Lock()
		attempts++
		f := shouldFail
		failWebhook.Unlock()
		if f {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("upstream down"))
			return
		}
		cap.add(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}, &now)

	// 1. Account 401 fires while webhook returns 500 -> all 3 delivery attempts fail.
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:         401,
			Name:              "acc-401",
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: true,
			ShortAuthErrors:   3,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}

	failWebhook.Lock()
	a1 := attempts
	failWebhook.Unlock()
	if a1 != 3 {
		t.Fatalf("expected 3 delivery attempts (1 + 2 retries), got %d", a1)
	}

	eng.mu.Lock()
	st401 := eng.state.Entities[EventAccountAuthDead+":account:401"]
	hourlyAfterFail := len(eng.state.HourlySentTimestamps)
	eng.mu.Unlock()
	if st401.NotifiedInEpisode || st401.LastNotifiedAt != nil {
		t.Fatalf("failed delivery must NOT mark NotifiedInEpisode/LastNotifiedAt, got %+v", st401)
	}
	if st401.LastAttemptFailedAt == nil {
		t.Fatalf("expected LastAttemptFailedAt set after all-channel failure")
	}
	if hourlyAfterFail != 0 {
		t.Fatalf("expected hourly quota refunded after delivery failure, got %d", hourlyAfterFail)
	}
	if diag := eng.Diagnostics(now); diag.DeliveryFailures24h != 1 {
		t.Fatalf("expected DeliveryFailures24h=1 in O(1) ring buffer, got %d", diag.DeliveryFailures24h)
	}

	// 2. Inside 3m deliveryRetryBackoff (+1m): MUST NOT retry immediately (no storm).
	now = now.Add(1 * time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:         401,
			Name:              "acc-401",
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: true,
			ShortAuthErrors:   3,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	failWebhook.Lock()
	a2 := attempts
	failWebhook.Unlock()
	if a2 != 3 {
		t.Fatalf("expected 3m deliveryRetryBackoff to suppress retry at +1m, got attempts=%d", a2)
	}

	// 3. Recover acc-401 -> ZERO ghost recovery (even if webhook is now healthy) because NotifiedInEpisode==false!
	failWebhook.Lock()
	shouldFail = false
	failWebhook.Unlock()
	now = now.Add(1 * time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:         401,
			Name:              "acc-401",
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: false,
			ShortSuccesses:    3,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 0 {
		t.Fatalf("ghost recovery emitted for failed-delivery entity! count=%d", cap.count())
	}

	// 4. Retry succeeds after 3m backoff (NOT locked out for 30m cooldown!).
	failWebhook.Lock()
	shouldFail = true
	failWebhook.Unlock()
	now = now.Add(5 * time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:         402,
			Name:              "acc-402",
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: true,
			ShortAuthErrors:   3,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 0 {
		t.Fatalf("expected 0 delivered while failing, got %d", cap.count())
	}

	// Restore webhook and advance 3m01s (well inside 30m cooldown, past 3m backoff).
	failWebhook.Lock()
	shouldFail = false
	failWebhook.Unlock()
	now = now.Add(3*time.Minute + time.Second)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:         402,
			Name:              "acc-402",
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: true,
			ShortAuthErrors:   3,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 1 {
		t.Fatalf("expected retry after 3m backoff to succeed (no 30m lockout), got count=%d", cap.count())
	}
	eng.mu.Lock()
	st402 := eng.state.Entities[EventAccountAuthDead+":account:402"]
	eng.mu.Unlock()
	if !st402.NotifiedInEpisode || st402.LastNotifiedAt == nil || st402.LastAttemptFailedAt != nil || st402.MaxNotifiedSeverity != SeverityCritical {
		t.Fatalf("expected confirmed delivery state updated, got %+v", st402)
	}

	// Now recovery emits 1 real ActionResolved.
	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:         402,
			Name:              "acc-402",
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: false,
			ShortSuccesses:    3,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 2 || cap.last()["batch_kind"] != ActionResolved {
		t.Fatalf("expected ActionResolved after confirmed firing, count=%d last=%v", cap.count(), cap.last())
	}
}

func TestAlerting_ActionResolvedExemptFromHourlyQuota(t *testing.T) {
	cap := &capturedWebhook{}
	now := time.Date(2026, 12, 29, 5, 0, 0, 0, time.UTC)
	eng, disp, store, _ := setupTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}, &now)

	aggFalse := false
	maxH := 5
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{
		BatchAggregate:   &aggFalse,
		MaxAlertsPerHour: &maxH,
	}); err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}

	// Fill 5/5 hourly quota with 5 firing accounts.
	accs := make([]AccountSignal, 0, 7)
	for i := 1; i <= 5; i++ {
		accs = append(accs, AccountSignal{
			AccountID:         int64(i),
			Name:              fmt.Sprintf("q-%d", i),
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: true,
			ShortAuthErrors:   3,
		})
	}
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts:   accs,
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 5 {
		t.Fatalf("expected 5 firing batches filling quota, got %d", cap.count())
	}

	// Subcase A: Pure ActionResolved bypasses full 5/5 hourly quota!
	now = now.Add(time.Minute)
	accs[0].ConfirmedAuthDead = false
	accs[0].ShortSuccesses = 3
	accs[0].ShortAuthErrors = 0
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts:   accs,
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 6 || cap.last()["batch_kind"] != ActionResolved {
		t.Fatalf("pure ActionResolved must bypass MaxAlertsPerHour, count=%d last=%v", cap.count(), cap.last())
	}
	eng.mu.Lock()
	qLen := len(eng.state.HourlySentTimestamps)
	eng.mu.Unlock()
	if qLen != 5 {
		t.Fatalf("ActionResolved must NOT consume hourly quota, got len=%d", qLen)
	}

	// Subcase B: ActionMixed under full quota with BatchAggregate=true MUST split:
	// firing event suppressed_rate_limit, resolved event delivered as ActionResolved!
	aggTrue := true
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{BatchAggregate: &aggTrue}); err != nil {
		t.Fatalf("UpdatePolicy aggTrue: %v", err)
	}
	now = now.Add(time.Minute)
	accs[1].ConfirmedAuthDead = false // acc 2 recovers (ActionResolved)
	accs[1].ShortSuccesses = 3
	accs[1].ShortAuthErrors = 0
	accs = append(accs, AccountSignal{ // acc 7 newly fires (ActionFiring -> rate limited)
		AccountID:         7,
		Name:              "q-7",
		Status:            "active",
		Schedulable:       true,
		ConfirmedAuthDead: true,
		ShortAuthErrors:   3,
	})
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts:   accs,
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 7 {
		t.Fatalf("ActionMixed split must still deliver ActionResolved batch, got count=%d", cap.count())
	}
	if cap.last()["batch_kind"] != ActionResolved || int(cap.last()["total_events"].(float64)) != 1 {
		t.Fatalf("expected split batch_kind=resolved total_events=1, got %+v", cap.last())
	}
	eng.mu.Lock()
	st7 := eng.state.Entities[EventAccountAuthDead+":account:7"]
	eng.mu.Unlock()
	if st7.NotifiedInEpisode {
		t.Fatalf("rate-limited firing account:7 must NOT be marked NotifiedInEpisode")
	}
	rlHist, err := store.ListHistory(HistoryFilter{Statuses: []string{StatusSuppressedRateLimit}})
	if err != nil || rlHist.Total < 1 {
		t.Fatalf("expected suppressed_rate_limit recorded for split firing event, total=%d err=%v", rlHist.Total, err)
	}
}

func TestAlerting_TTFTCircuitBreak_PostApplyAndDeadSilentClose(t *testing.T) {
	cap := &capturedWebhook{}
	now := time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)
	eng, disp, _, _ := setupTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}, &now)

	ttftMs := 19000

	// 1. Live auto tick where Sub2API apply did NOT succeed (CircuitBrokenByPlugin=false, PriorityAction="", HysteresisStatus="") -> 0 false ttft_circuit_break!
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "auto",
		Mode:       "auto",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:              501,
			Name:                   "ttft-501",
			Platform:               "anthropic",
			Status:                 "active",
			Schedulable:            true,
			SevereTTFTCircuitBreak: true,
			CircuitBrokenByPlugin:  false,
			ShortTTFTAvgMs:         &ttftMs,
			TTFTCircuitBreakAvgMs:  15000,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 0 || eng.IsEntityFiring(EventTTFTCircuitBreak, "account:501") {
		t.Fatalf("ttft_circuit_break must NOT fire before actual post-apply CircuitBrokenByPlugin=true, count=%d", cap.count())
	}

	// 2. Post-apply CircuitBrokenByPlugin=true -> fires ttft_circuit_break (critical).
	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "auto",
		Mode:       "auto",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:              501,
			Name:                   "ttft-501",
			Platform:               "anthropic",
			Status:                 "active",
			Schedulable:            false,
			SevereTTFTCircuitBreak: true,
			CircuitBrokenByPlugin:  true,
			ShortTTFTAvgMs:         &ttftMs,
			TTFTCircuitBreakAvgMs:  15000,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 1 || !eng.IsEntityFiring(EventTTFTCircuitBreak, "account:501") {
		t.Fatalf("expected ttft_circuit_break to fire after apply, count=%d", cap.count())
	}

	// 3. Account 501 degrades to auth dead -> account_auth_dead fires critical, while ttft_circuit_break silently closes with ZERO misleading TTFT recovery alert!
	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "auto",
		Mode:       "auto",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:              501,
			Name:                   "ttft-501",
			Platform:               "anthropic",
			Status:                 "active",
			HealthState:            "dead",
			ConfirmedAuthDead:      true,
			ShortAuthErrors:        4,
			CircuitBrokenByPlugin:  false,
			SevereTTFTCircuitBreak: false,
		}},
	})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if cap.count() != 2 {
		t.Fatalf("expected 1 new batch for account_auth_dead, got count=%d", cap.count())
	}
	last := cap.last()
	if last["batch_kind"] != ActionFiring || int(last["total_events"].(float64)) != 1 {
		t.Fatalf("expected ONLY account_auth_dead firing (zero fake TTFT recovery), got %+v", last)
	}
	ev0 := last["events"].([]any)[0].(map[string]any)
	if ev0["event_type"] != EventAccountAuthDead || ev0["action"] != ActionFiring {
		t.Fatalf("expected account_auth_dead firing event, got %+v", ev0)
	}
	if eng.IsEntityFiring(EventTTFTCircuitBreak, "account:501") {
		t.Fatalf("expected ttft_circuit_break silently closed to OK when account became dead")
	}
	if !eng.IsEntityFiring(EventAccountAuthDead, "account:501") {
		t.Fatalf("expected account_auth_dead firing")
	}
}

func TestEngine_SetPluginEnabledBlocksInFlightEvaluateSnapshot(t *testing.T) {
	cap := &capturedWebhook{}
	now := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	eng, disp, store, _ := setupTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}, &now)

	var pluginEnabled atomic.Bool
	pluginEnabled.Store(false)
	eng.SetPluginEnabled(pluginEnabled.Load)

	deadSnap := HealthSnapshot{
		ObservedAt: now,
		Trigger:    "auto",
		Mode:       "auto",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:         601,
			Name:              "disabled-check-acc",
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: true,
			ShortAuthErrors:   4,
		}},
		AutoApplyError:      "upstream_auth_failed_401",
		AutoApplyHTTPStatus: 401,
		AutoApplyEligible:   1,
		AutoApplyFailed:     1,
	}

	// 1. Direct call while disabled: 0 state mutation, 0 enqueued jobs, no state.json written.
	eng.EvaluateSnapshot(deadSnap)
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	eng.mu.Lock()
	entCount := len(eng.state.Entities)
	hourlyCount := len(eng.state.HourlySentTimestamps)
	inflightCount := len(eng.inflightAttempts)
	activeCount := len(eng.activeAttemptByKey)
	eng.mu.Unlock()
	if entCount != 0 || hourlyCount != 0 || inflightCount != 0 || activeCount != 0 {
		t.Fatalf("expected 0 state mutation when plugin disabled, got entities=%d hourly=%d inflight=%d active=%d",
			entCount, hourlyCount, inflightCount, activeCount)
	}
	if disp.QueueDepth() != 0 || cap.count() != 0 {
		t.Fatalf("expected 0 enqueued/delivered jobs when plugin disabled, got depth=%d delivered=%d",
			disp.QueueDepth(), cap.count())
	}
	if _, err := os.Stat(store.StatePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected state.json not written when plugin disabled, stat err=%v", err)
	}

	// 2. Simulated in-flight race: EvaluateSnapshot enters while enabled, waits on Engine.mu,
	// Disable flips pluginEnabled=false before Engine.mu is released -> EvaluateSnapshot aborts cleanly inside Engine.mu!
	pluginEnabled.Store(true)
	eng.mu.Lock()
	entered := make(chan struct{})
	done := make(chan struct{})
	go func() {
		close(entered)
		eng.EvaluateSnapshot(deadSnap)
		close(done)
	}()
	<-entered
	// Give the goroutine a brief moment to block on eng.mu.Lock(), then disable before unlocking.
	time.Sleep(15 * time.Millisecond)
	pluginEnabled.Store(false)
	eng.mu.Unlock()
	<-done

	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle after raced tick")
	}
	eng.mu.Lock()
	entCount = len(eng.state.Entities)
	hourlyCount = len(eng.state.HourlySentTimestamps)
	inflightCount = len(eng.inflightAttempts)
	activeCount = len(eng.activeAttemptByKey)
	eng.mu.Unlock()
	if entCount != 0 || hourlyCount != 0 || inflightCount != 0 || activeCount != 0 {
		t.Fatalf("in-flight EvaluateSnapshot mutated state after Disable: entities=%d hourly=%d inflight=%d active=%d",
			entCount, hourlyCount, inflightCount, activeCount)
	}
	if disp.QueueDepth() != 0 || cap.count() != 0 {
		t.Fatalf("in-flight EvaluateSnapshot enqueued/delivered jobs after Disable: depth=%d delivered=%d",
			disp.QueueDepth(), cap.count())
	}

	// 3. Re-enable -> EvaluateSnapshot immediately evaluates and delivers.
	pluginEnabled.Store(true)
	eng.EvaluateSnapshot(deadSnap)
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle after re-enable")
	}
	if cap.count() != 1 || !eng.IsEntityFiring(EventAccountAuthDead, "account:601") {
		t.Fatalf("expected delivery after re-enable, got count=%d firing=%v",
			cap.count(), eng.IsEntityFiring(EventAccountAuthDead, "account:601"))
	}
}

func TestEngine_CancelPurgedJobsClearsInflightAndRefundsQuota(t *testing.T) {
	cap := &capturedWebhook{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	guard, err := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatalf("NewSSRFGuard: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	// Keep dispatcher UNSTARTED initially so enqueued jobs remain pending in d.jobs for PurgePending().
	disp := NewDispatcher(store, guard, logger)
	disp.retryBackoffs = []time.Duration{2 * time.Millisecond}

	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	now := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	eng.nowFunc = func() time.Time { return now }

	var pluginEnabled atomic.Bool
	pluginEnabled.Store(true)
	eng.SetPluginEnabled(pluginEnabled.Load)

	en := true
	cd := 30
	maxH := 5
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{
		Enabled:          &en,
		CooldownMinutes:  &cd,
		MaxAlertsPerHour: &maxH,
	}); err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}
	for _, name := range []string{"Hook-A", "Hook-B"} {
		if _, err := eng.CreateChannel(ChannelUpsertRequest{
			Name:        name,
			Type:        ChannelTypeWebhook,
			WebhookURL:  srv.URL + "/hook",
			AuthMode:    AuthModeNone,
			MinSeverity: SeverityInfo,
		}); err != nil {
			t.Fatalf("CreateChannel %s: %v", name, err)
		}
	}

	stateKey := EventAccountAuthDead + ":account:701"
	snap := HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:         701,
			Name:              "purge-cancel-acc",
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: true,
			ShortAuthErrors:   4,
		}},
	}

	// Tick 1 enqueues 2 channel jobs (1 shared inflightAttempt with remaining=2, 2 hourly quota reservations).
	eng.EvaluateSnapshot(snap)
	if disp.QueueDepth() != 2 {
		t.Fatalf("expected 2 queued jobs before PurgePending, got %d", disp.QueueDepth())
	}
	eng.mu.Lock()
	if len(eng.inflightAttempts) != 1 || len(eng.activeAttemptByKey) != 1 {
		t.Fatalf("expected 1 active inflight attempt before purge, got inflight=%d active=%d",
			len(eng.inflightAttempts), len(eng.activeAttemptByKey))
	}
	if len(eng.state.HourlySentTimestamps) != 2 {
		t.Fatalf("expected 2 reserved hourly quota slots before purge, got %d", len(eng.state.HourlySentTimestamps))
	}
	eng.mu.Unlock()

	// Disable plugin, drain pending jobs, and cancel them incrementally to verify multi-channel refcount & refund.
	pluginEnabled.Store(false)
	purged := disp.PurgePending()
	if len(purged) != 2 {
		t.Fatalf("expected PurgePending to return 2 drained jobs, got %d", len(purged))
	}
	if !disp.WaitIdle(time.Second) {
		t.Fatal("expected WaitIdle=true after PurgePending")
	}

	// Cancel 1st channel job: remaining drops 2->1 (still active), hourly quota drops 2->1.
	eng.CancelPurgedJobs(purged[:1])
	eng.mu.Lock()
	if len(eng.inflightAttempts) != 1 || len(eng.activeAttemptByKey) != 1 {
		t.Fatalf("expected attempt still active after canceling 1 of 2 channel jobs, got inflight=%d active=%d",
			len(eng.inflightAttempts), len(eng.activeAttemptByKey))
	}
	if len(eng.state.HourlySentTimestamps) != 1 {
		t.Fatalf("expected 1 hourly slot remaining after partial cancel, got %d", len(eng.state.HourlySentTimestamps))
	}
	eng.mu.Unlock()

	// Cancel 2nd channel job: remaining drops 1->0 -> inflightAttempts & activeAttemptByKey cleared, quota refunded to 0 and persisted!
	eng.CancelPurgedJobs(purged[1:])
	eng.mu.Lock()
	if len(eng.inflightAttempts) != 0 || len(eng.activeAttemptByKey) != 0 {
		t.Fatalf("expected inflight tracking completely cleared, got inflight=%d active=%d",
			len(eng.inflightAttempts), len(eng.activeAttemptByKey))
	}
	if len(eng.state.HourlySentTimestamps) != 0 {
		t.Fatalf("expected hourly quota refunded to 0, got %d", len(eng.state.HourlySentTimestamps))
	}
	st := eng.state.Entities[stateKey]
	eng.mu.Unlock()
	if st.LastAttemptFailedAt != nil || st.NotifiedInEpisode {
		t.Fatalf("canceled jobs must NOT mark LastAttemptFailedAt or NotifiedInEpisode, got %+v", st)
	}
	reloaded := store.LoadState(nil)
	if len(reloaded.HourlySentTimestamps) != 0 {
		t.Fatalf("expected refunded hourly quota persisted to state.json, got %d", len(reloaded.HourlySentTimestamps))
	}

	// Start dispatcher and re-enable just 10s later (well inside 2m inflightAttemptTimeout & 30m cooldown):
	// MUST fire immediately without 2m suppression!
	disp.Start()
	defer disp.Shutdown(5 * time.Second)
	pluginEnabled.Store(true)
	now = now.Add(10 * time.Second)
	snap.ObservedAt = now
	eng.EvaluateSnapshot(snap)
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("dispatcher did not become idle after re-enable tick")
	}
	if cap.count() != 2 {
		t.Fatalf("expected immediate delivery to both channels on re-enable without 2m suppression, got %d", cap.count())
	}
	eng.mu.Lock()
	stAfter := eng.state.Entities[stateKey]
	hourlyAfter := len(eng.state.HourlySentTimestamps)
	eng.mu.Unlock()
	if !stAfter.NotifiedInEpisode || hourlyAfter != 2 {
		t.Fatalf("expected NotifiedInEpisode=true and hourly=2 after re-enable delivery, got notified=%v hourly=%d",
			stAfter.NotifiedInEpisode, hourlyAfter)
	}
}

func TestEmitGroupCapacityRiskOverride_TargetedAndResolves(t *testing.T) {
	now := time.Now().UTC()
	cap := &capturedWebhook{}
	e, disp, store, _ := setupTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		cap.add(raw)
		w.WriteHeader(http.StatusOK)
	}, &now)
	legacyGroupConfirmation(t, e)
	other := GroupSignal{GroupKey: "group:2", TotalActiveAccounts: 1}
	e.EvaluateSnapshot(HealthSnapshot{ObservedAt: now, Groups: []GroupSignal{other}})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("initial dispatch timeout")
	}
	const token = "123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw"
	const jwt = "eyJhbGciOiJIUzI1NiJ9.payload.sig"
	e.EmitGroupCapacityRiskOverride(BlackoutOverrideSignal{ObservedAt: now.Add(time.Second), AccountID: 101, AccountName: "alpha sk-proj-1234567890abcdef " + token, Reason: "urgent " + jwt + " db_password=secret123 Bearer user:secret", Groups: []BlackoutOverrideGroupSignal{{GroupKey: "group:1", DisplayName: "East admin_api_key=secret456", TotalActiveAccounts: 1}, {GroupKey: "group:3", TotalActiveAccounts: 2, AvailableAccountsAfter: 1}}})
	if !disp.WaitIdle(3 * time.Second) {
		t.Fatal("override dispatch timeout")
	}
	payload, err := json.Marshal(cap.last())
	if err != nil {
		t.Fatal(err)
	}
	history, err := os.ReadFile(store.HistoryPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{string(payload), string(history)} {
		if !strings.Contains(text, "group:1") || !strings.Contains(text, "***REDACTED***") {
			t.Fatalf("missing redacted override: %s", text)
		}
		for _, secret := range []string{token, "AAHdqTcv", "1234567890abcdef", jwt, "secret123", "secret456", ":secret"} {
			if strings.Contains(text, secret) {
				t.Fatal("credential leak")
			}
		}
	}
	if !strings.Contains(string(payload), "forced_blackout_override") || !strings.Contains(string(payload), "urgent") {
		t.Fatalf("wrong webhook %s", payload)
	}
	if !e.IsEntityFiring(EventGroupCapacityRisk, "group:2") || !e.IsEntityFiring(EventGroupCapacityRisk, "group:1") || e.IsEntityFiring(EventGroupCapacityRisk, "group:3") {
		t.Fatal("targeted override swept unrelated groups")
	}
	if e.state.Entities[EventGroupCapacityRisk+":group:1"].Severity != SeverityCritical {
		t.Fatal("must be critical")
	}
	e.EvaluateSnapshot(HealthSnapshot{ObservedAt: now.Add(2 * time.Second), Groups: []GroupSignal{other, {GroupKey: "group:1", TotalActiveAccounts: 1, AvailableAccounts: 1}}})
	if e.IsEntityFiring(EventGroupCapacityRisk, "group:1") {
		t.Fatal("recovery failed")
	}
}

func TestR2SanitizeTextBareCredentials(t *testing.T) {
	for _, s := range []string{"Bearer user:pass", "sk-project-secret123", "eyJfixture.payload.sig", "123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw", "api_key=example", "token=example", "secret=example", "password=example", "bot_token=example", "admin_api_key=example", "db_password=example", "refresh_token=example", "client_secret=example"} {
		if got := SanitizeText("note\n" + s); got != "note ***REDACTED***" {
			t.Error(got)
		}
	}
}
